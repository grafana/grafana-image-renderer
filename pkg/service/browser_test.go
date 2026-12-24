package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/grafana/grafana-image-renderer/pkg/traces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestForwardedHeadersRequireMatchingHostnameSchemeAndPort(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, domain, renderURL, requestURL string
		wantForwarded                       bool
	}{
		{
			name: "domain supplies hostname and render URL supplies port", domain: "Grafana.Example.:3000",
			renderURL: "https://frontend.example:08443/dashboard", requestURL: "https://grafana.example.:8443/panel", wantForwarded: true,
		},
		{
			name: "trailing dot changes hostname match", domain: "grafana.example",
			renderURL: "https://grafana.example/dashboard", requestURL: "https://grafana.example./panel",
		},
		{
			name: "equivalent IPv6 literals", domain: "2001:0db8::1",
			renderURL: "http://[2001:0db8::1]:3000/dashboard", requestURL: "http://[2001:db8::1]:3000/panel", wantForwarded: true,
		},
		{
			name: "Unicode domain matches ASCII request hostname with trailing dot", domain: "BÜCHER.Example。",
			renderURL: "https://bücher.example./dashboard", requestURL: "https://xn--bcher-kva.example./panel", wantForwarded: true,
		},
		{
			name: "ASCII domain matches Unicode request hostname", domain: "test_host.xn--bcher-kva.example",
			renderURL: "https://test_host.xn--bcher-kva.example/dashboard", requestURL: "https://test_host.bücher.example/panel", wantForwarded: true,
		},
		{
			name: "Unicode domain uses non-transitional mapping", domain: "faß.example",
			renderURL: "https://faß.example/dashboard", requestURL: "https://fass.example/panel",
		},
		{
			name: "equivalent internationalized hostnames on different ports", domain: "bücher.example",
			renderURL: "https://bücher.example/dashboard", requestURL: "https://xn--bcher-kva.example:8443/panel",
		},
		{
			name: "implicit HTTPS port in render URL", domain: "grafana.example",
			renderURL: "https://grafana.example/dashboard", requestURL: "https://grafana.example:443/panel", wantForwarded: true,
		},
		{
			name: "implicit HTTP port in browser request", domain: "grafana.example",
			renderURL: "http://grafana.example:80/dashboard", requestURL: "http://grafana.example/panel", wantForwarded: true,
		},
		{
			name: "different port on same host", domain: "grafana.example",
			renderURL: "https://grafana.example/dashboard", requestURL: "https://grafana.example:8443/panel",
		},
		{
			name: "different scheme on same host and port", domain: "grafana.example",
			renderURL: "https://grafana.example:8443/dashboard", requestURL: "http://grafana.example:8443/panel",
		},
		{
			name: "subdomain", domain: "grafana.example",
			renderURL: "https://grafana.example/dashboard", requestURL: "https://assets.grafana.example/panel",
		},
		{
			name: "suffix match", domain: "grafana.example",
			renderURL: "https://grafana.example/dashboard", requestURL: "https://other-grafana.example/panel",
		},
		{
			name: "non-HTTP scheme", domain: "grafana.example",
			renderURL: "https://grafana.example/dashboard", requestURL: "wss://grafana.example/live",
		},
		{
			name: "render URL without HTTP origin", domain: "grafana.example",
			renderURL: "http:dashboard", requestURL: "http://grafana.example/panel",
		},
		{
			name: "render URL with invalid internationalized hostname", domain: "grafana.example",
			renderURL: "https://bad\u200d.example/dashboard", requestURL: "https://grafana.example/panel",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := WithHeadersForDomain(tc.domain, map[string]string{"X-Test-Header": "forwarded"})(config.BrowserConfig{})
			require.NoError(t, err)
			request := &network.Request{URL: tc.requestURL, Headers: network.Headers{
				"x-test-header": "original",
				"Accept":        "text/html",
			}}
			want := []*fetch.HeaderEntry{{Name: "Accept", Value: "text/html"}}
			if tc.wantForwarded {
				want = append(want, &fetch.HeaderEntry{Name: "X-Test-Header", Value: "forwarded"})
			} else {
				want = append(want, &fetch.HeaderEntry{Name: "x-test-header", Value: "original"})
			}
			require.ElementsMatch(t, want, continuedRequestHeaders(request, cfg.ForwardedHeaders, parseHTTPOrigin(tc.renderURL)))
		})
	}
}

func TestWithHeadersForDomainRejectsInvalidDomain(t *testing.T) {
	t.Parallel()

	for _, domain := range []string{"", "https://grafana.example", "grafana.example/panel", "user@grafana.example", "*.grafana.example", "bad\u200d.example", "bad／host.example"} {
		_, err := WithHeadersForDomain(domain, map[string]string{"X-Test-Header": "forwarded"})(config.BrowserConfig{})
		assert.ErrorIs(t, err, ErrInvalidBrowserOption, "domain %q", domain)
	}
}

type recordingExecutor struct {
	method string
	params any
}

func (e *recordingExecutor) Execute(_ context.Context, method string, params, _ any) error {
	e.method, e.params = method, params
	return nil
}

func TestSetCookieSpanOmitsRenderKey(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	ctx := traces.WithTracerProvider(t.Context(), provider)
	executor := &recordingExecutor{}
	const key = "synthetic-render-key"
	cookie := network.SetCookie("renderKey", key).WithDomain("grafana.example")
	require.NoError(t, setCookies([]*network.SetCookieParams{cookie}).Do(cdp.WithExecutor(ctx, executor)))
	require.Equal(t, network.CommandSetCookie, executor.method)
	require.Equal(t, cookie, executor.params)
	require.Equal(t, key, cookie.Value)

	spans := recorder.Ended()
	require.Len(t, spans, 2)
	span := spans[0] // The cookie span ends before its parent.
	require.Equal(t, "setCookie", span.Name())
	require.Contains(t, span.Attributes(), attribute.String("name", cookie.Name))
	require.NotContains(t, fmt.Sprint(span.Attributes(), span.Events(), span.Status()), key)
}

func TestShouldTrackReadinessNetworkRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		event    *network.EventRequestWillBeSent
		expected bool
	}{
		{
			name:     "nil event",
			event:    nil,
			expected: false,
		},
		{
			name:     "nil request payload",
			event:    &network.EventRequestWillBeSent{},
			expected: false,
		},
		{
			name: "http URL",
			event: &network.EventRequestWillBeSent{
				LoaderID: "loader-1",
				Request:  &network.Request{URL: "http://example.com/path"},
			},
			expected: true,
		},
		{
			name: "https URL uppercase scheme",
			event: &network.EventRequestWillBeSent{
				LoaderID: "loader-1",
				Request:  &network.Request{URL: "HTTPS://example.com/path"},
			},
			expected: true,
		},
		{
			name: "worker request without loader ID",
			event: &network.EventRequestWillBeSent{
				Type:    network.ResourceTypeScript,
				Request: &network.Request{URL: "https://example.com/worker.mjs"},
			},
			expected: false,
		},
		{
			name: "blob URL",
			event: &network.EventRequestWillBeSent{
				Request: &network.Request{URL: "blob:http://example.com/worker"},
			},
			expected: false,
		},
		{
			name: "event source request",
			event: &network.EventRequestWillBeSent{
				Type:    network.ResourceTypeEventSource,
				Request: &network.Request{URL: "https://example.com/events"},
			},
			expected: false,
		},
		{
			name: "websocket request",
			event: &network.EventRequestWillBeSent{
				Type:    network.ResourceTypeWebSocket,
				Request: &network.Request{URL: "wss://example.com/live"},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, shouldTrackReadinessNetworkRequest(tt.event))
		})
	}
}

func TestReadinessNetworkObserverTracksUniqueRequestIDs(t *testing.T) {
	t.Parallel()

	observer := newReadinessNetworkObserver()

	first := &network.EventRequestWillBeSent{
		RequestID: network.RequestID("req-1"),
		LoaderID:  "loader-1",
		Request:   &network.Request{URL: "https://example.com/main.js"},
	}
	assert.True(t, observer.onRequestWillBeSent(first))
	assert.Equal(t, int64(1), observer.inflight())

	// Redirect / duplicate request events for the same RequestID should not increase inflight count.
	assert.False(t, observer.onRequestWillBeSent(first))
	assert.Equal(t, int64(1), observer.inflight())

	observer.onRequestCompleted(network.RequestID("req-1"))
	assert.Equal(t, int64(0), observer.inflight())

	// Duplicate completion events should be ignored and never make inflight negative.
	observer.onRequestCompleted(network.RequestID("req-1"))
	assert.Equal(t, int64(0), observer.inflight())
}

func TestReadinessNetworkObserverIgnoresUntrackedRequests(t *testing.T) {
	t.Parallel()

	observer := newReadinessNetworkObserver()

	assert.False(t, observer.onRequestWillBeSent(&network.EventRequestWillBeSent{
		RequestID: network.RequestID("blob-1"),
		Request:   &network.Request{URL: "blob:https://example.com/worker"},
	}))
	assert.Equal(t, int64(0), observer.inflight())

	observer.onRequestCompleted(network.RequestID("blob-1"))
	assert.Equal(t, int64(0), observer.inflight())
}

func TestWithPageScaleFactorClampsToMax(t *testing.T) {
	t.Parallel()

	t.Run("clamps when above max", func(t *testing.T) {
		t.Parallel()

		cfg := config.BrowserConfig{
			DefaultRequestConfig: config.RequestConfig{
				PageScaleFactor:    1.0,
				MaxPageScaleFactor: 4.0,
			},
		}

		updated, err := WithPageScaleFactor(10)(cfg)
		require.NoError(t, err)
		assert.Equal(t, 4.0, updated.DefaultRequestConfig.PageScaleFactor)
	})

	t.Run("keeps requested value when within max", func(t *testing.T) {
		t.Parallel()

		cfg := config.BrowserConfig{
			DefaultRequestConfig: config.RequestConfig{
				PageScaleFactor:    1.0,
				MaxPageScaleFactor: 4.0,
			},
		}

		updated, err := WithPageScaleFactor(2)(cfg)
		require.NoError(t, err)
		assert.Equal(t, 2.0, updated.DefaultRequestConfig.PageScaleFactor)
	})

	t.Run("clamps to a raised max", func(t *testing.T) {
		t.Parallel()

		cfg := config.BrowserConfig{
			DefaultRequestConfig: config.RequestConfig{
				PageScaleFactor:    1.0,
				MaxPageScaleFactor: 5.0,
			},
		}

		updated, err := WithPageScaleFactor(10)(cfg)
		require.NoError(t, err)
		assert.Equal(t, 5.0, updated.DefaultRequestConfig.PageScaleFactor)
	})

	t.Run("rejects non-positive factor", func(t *testing.T) {
		t.Parallel()

		cfg := config.BrowserConfig{
			DefaultRequestConfig: config.RequestConfig{
				PageScaleFactor:    1.0,
				MaxPageScaleFactor: 4.0,
			},
		}

		_, err := WithPageScaleFactor(0)(cfg)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidBrowserOption)
	})
}
