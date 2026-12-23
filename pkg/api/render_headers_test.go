package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/grafana/grafana-image-renderer/pkg/service"
	"github.com/grafana/grafana-image-renderer/pkg/traces"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func browserConfigForRenderTest(t *testing.T) config.BrowserConfig {
	t.Helper()

	chrome := os.Getenv("RENDERER_TEST_BROWSER")
	if chrome == "" {
		t.Skip("set RENDERER_TEST_BROWSER to run with Chromium")
	}
	return config.BrowserConfig{
		Path:     chrome,
		TimeZone: time.UTC,
		DefaultRequestConfig: config.RequestConfig{
			MinWidth: 400, MinHeight: 200, PageScaleFactor: 1,
		},
	}
}

func TestRenderForwardedHeaders(t *testing.T) {
	browserConfig := browserConfigForRenderTest(t)

	previousPropagator := otel.GetTextMapPropagator()
	// Keep OpenTelemetry's default propagator a no-op if it delegates to the first replacement.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagator) })
	provider := sdktrace.NewTracerProvider()
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	ctx := traces.WithTracerProvider(t.Context(), provider)

	for _, tc := range []struct {
		name, endpoint, forwardHeaders, domain string
		wantForwarding                         bool
	}{
		{name: "PNG", endpoint: "/render", forwardHeaders: "X-Test-Header,x-test-context,tracestate", domain: "127.0.0.1", wantForwarding: true},
		{name: "CSV", endpoint: "/render/csv", forwardHeaders: "X-Test-Header,x-test-context,tracestate", domain: "127.0.0.1", wantForwarding: true},
		{name: "unset configuration", endpoint: "/render", domain: "127.0.0.1"},
		{name: "missing domain", endpoint: "/render/csv", forwardHeaders: "X-Test-Header,x-test-context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("API_FORWARD_HEADERS", tc.forwardHeaders)
			var apiConfig config.APIConfig
			cmd := &cli.Command{
				Flags: config.APIFlags(),
				Action: func(_ context.Context, c *cli.Command) (err error) {
					apiConfig, err = config.APIConfigFromCommand(c)
					return err
				},
			}
			require.NoError(t, cmd.Run(t.Context(), []string{"renderer"}))

			var mu sync.Mutex
			requests := make(map[string]http.Header)
			recordRequest := func(r *http.Request) {
				mu.Lock()
				requests[r.URL.Path] = r.Header.Clone()
				mu.Unlock()
			}
			otherPort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recordRequest(r)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer otherPort.Close()

			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recordRequest(r)
				otherHost := "http://" + strings.Replace(r.Host, "127.0.0.1", "localhost", 1)
				switch r.URL.Path {
				case "/page":
					w.Header().Set("Content-Type", "text/html")
					_, _ = fmt.Fprintf(w, `<img src="/same"><img src="%s/other"><img src="%s/other-port"><img src="/redirect">
					<script>
					window.__grafanaRenderBindingSupported = true;
					window.addEventListener('load', () => {
						window.__grafanaImageRendererMessageChannel?.('ready');
						const link = document.createElement('a');
						link.href = 'data:text/csv,value%%0A42%%0A';
						link.download = 'data.csv';
						link.click();
					});
					</script>`, otherHost, otherPort.URL)
				case "/redirect":
					http.Redirect(w, r, otherHost+"/redirected", http.StatusFound)
				default:
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer target.Close()

			rateLimit := config.RateLimitConfig{Disabled: true, TrackerInterval: time.Second, TrackerDecay: 1}
			processes := service.NewProcessStatService(rateLimit)
			browser := service.NewBrowserService(browserConfig, processes)
			serverConfig := config.ServerConfig{AuthTokens: []string{"renderer-secret"}}
			handler, err := NewHandler(prometheus.NewRegistry(), serverConfig, apiConfig, rateLimit, processes, browser, service.NewVersionService())
			require.NoError(t, err)

			query := url.Values{"url": {target.URL + "/page"}, "domain": {tc.domain}, "timeout": {"10"}}
			if tc.endpoint == "/render" {
				query.Set("encoding", "png")
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, tc.endpoint+"?"+query.Encode(), nil)
			request.Header.Set("X-Auth-Token", "renderer-secret")
			request.Header.Set("X-Test-Header", "test-header-value")
			request.Header.Set("X-Test-Context", "test-context")
			request.Header.Set("X-Unconfigured", "unconfigured")
			const traceState = "vendor=synthetic-tenant"
			if tc.wantForwarding {
				request.Header.Set("Traceparent", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
				request.Header.Set("Tracestate", traceState)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			if tc.endpoint == "/render/csv" {
				require.Equal(t, "value\n42\n", response.Body.String())
			}

			mu.Lock()
			defer mu.Unlock()
			for _, path := range []string{"/page", "/same", "/redirect", "/other", "/other-port", "/redirected"} {
				require.Contains(t, requests, path)
				headers := requests[path]
				if tc.wantForwarding && (path == "/page" || path == "/same" || path == "/redirect") {
					require.Equal(t, "test-header-value", headers.Get("X-Test-Header"), path)
					require.Equal(t, "test-context", headers.Get("X-Test-Context"), path)
					require.Equal(t, traceState, headers.Get("Tracestate"), path)
				} else {
					require.Empty(t, headers.Get("X-Test-Header"), path)
					require.Empty(t, headers.Get("X-Test-Context"), path)
					require.Empty(t, headers.Get("Tracestate"), path)
				}
				if tc.wantForwarding {
					require.Contains(t, headers.Get("Traceparent"), "0123456789abcdef0123456789abcdef", path)
				}
				require.Empty(t, headers.Get("X-Unconfigured"), path)
				require.Empty(t, headers.Get("X-Auth-Token"), path)
			}
		})
	}
}

func TestRenderCSVAppliesBrowserOptions(t *testing.T) {
	browserConfig := browserConfigForRenderTest(t)
	processes := service.NewProcessStatService(config.RateLimitConfig{TrackerInterval: time.Second, TrackerDecay: 1})
	browser := service.NewBrowserService(browserConfig, processes)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		rows := strings.Join([]string{r.Header.Get("Accept-Language"), r.Header.Get("X-Test-Header"), r.Header.Get("Cookie")}, "\n")
		_, _ = fmt.Fprintf(w, `<body><script>
			const link = document.createElement('a');
			link.href = %q;
			link.download = 'options.csv';
			link.click();
		</script></body>`, "data:text/csv,"+url.PathEscape(rows))
	}))
	defer target.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	contents, _, err := browser.RenderCSV(ctx, target.URL, "legacy-cookie", "127.0.0.1", "fr",
		service.WithHeader("X-Test-Header", "configured-header"),
		service.WithCookie("testCookie", "configured-cookie", "127.0.0.1"),
	)
	require.NoError(t, err)
	require.Contains(t, string(contents), "fr\n")
	require.Contains(t, string(contents), "renderKey=legacy-cookie")
	require.Contains(t, string(contents), "configured-header")
	require.Contains(t, string(contents), "testCookie=configured-cookie")
}
