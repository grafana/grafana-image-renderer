package acceptance

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
)

func TestBrowserReuse(t *testing.T) {
	LongTest(t)
	t.Parallel()

	rendererAuthToken := strings.Repeat("-", 512/8)
	joseSigner, err := jose.NewSigner(jose.SigningKey{
		Algorithm: jose.HS512,
		Key:       []byte(rendererAuthToken),
	}, nil)
	require.NoError(t, err, "could not create JWT signer")
	joseSignature, err := joseSigner.Sign([]byte(`{"renderUser": {"org_id": 1, "user_id": 1, "org_role": "Admin"}}`))
	require.NoError(t, err, "could not sign JWT")
	renderKey, err := joseSignature.CompactSerialize()
	require.NoError(t, err, "could not serialize JWT")

	net, err := network.New(t.Context())
	require.NoError(t, err, "could not create Docker network")
	testcontainers.CleanupNetwork(t, net)

	StartPrometheus(t, WithNetwork(net, "prometheus"))
	svc := StartImageRenderer(t,
		WithNetwork(net, "gir"),
		WithEnv("BROWSER_REUSE_ENABLED", "true"),
		// A low limit makes browsers get replaced while other renders are still running on them.
		WithEnv("BROWSER_REUSE_MAX_RENDERS", "2"),
		WithEnv("BROWSER_READINESS_TIMEOUT", "60s"),
		WithEnv("BROWSER_READINESS_NETWORK_IDLE_TIMEOUT", "60s"),
		WithEnv("BROWSER_READINESS_ITERATION_INTERVAL", "200ms"),
		WithEnv("BROWSER_READINESS_WAIT_FOR_N_QUERY_CYCLES", "5"),
	)
	_ = StartGrafana(t,
		WithNetwork(net, "grafana"),
		WithEnv("GF_RENDERING_SERVER_URL", "http://gir:8081/render"),
		WithEnv("GF_RENDERING_CALLBACK_URL", "http://grafana:3000/"),
		WithEnv("GF_RENDERING_RENDERER_TOKEN", rendererAuthToken))

	requestDashboard := func(tb testing.TB, id, renderKey string) []byte {
		tb.Helper()

		req, err := http.NewRequestWithContext(tb.Context(), http.MethodGet, svc.HTTPEndpoint+"/render", nil)
		require.NoError(tb, err, "could not construct HTTP request to Grafana")
		req.Header.Set("Accept", "image/png")
		req.Header.Set("X-Auth-Token", "-")
		query := req.URL.Query()
		query.Set("url", fmt.Sprintf("http://grafana:3000/d/%s?render=1&from=1699333200000&to=1699344000000&kiosk=true", id))
		query.Set("encoding", "png")
		query.Set("width", "1400")
		query.Set("height", "800")
		if renderKey != "" {
			query.Set("renderKey", renderKey)
			query.Set("domain", "grafana")
		}
		req.URL.RawQuery = query.Encode()

		resp, err := http.DefaultClient.Do(req)
		require.NoError(tb, err, "could not send HTTP request to Grafana")
		require.Equal(tb, http.StatusOK, resp.StatusCode, "unexpected HTTP status code from Grafana")

		return ReadBody(tb, resp.Body)
	}

	t.Run("concurrent renders", func(t *testing.T) {
		dashboards := []struct {
			id      string
			fixture string
			maxDiff uint64
		}{
			{id: "stat-panels", fixture: "render-panel-stat-panels.png", maxDiff: 81_000},
			{id: "bar-charts", fixture: "render-panel-bar-chart-panels.png", maxDiff: 145_000},
			{id: "gauge-panels", fixture: "render-panel-gauge-panels.png", maxDiff: 40_000},
		}
		for round := range 2 {
			for _, dashboard := range dashboards {
				t.Run(fmt.Sprintf("%s #%d", dashboard.id, round), func(t *testing.T) {
					t.Parallel()

					body := requestDashboard(t, dashboard.id, renderKey)
					AssertPixelDifference(t, ReadFixtureRGBA(t, dashboard.fixture), ReadRGBA(t, body), dashboard.maxDiff)
				})
			}
		}
	})

	t.Run("renders do not share cookies", func(t *testing.T) {
		// These two renders happen on the same browser: the first logs in with the render key, the second must not be logged in.
		const fixture = "render-panel-gauge-panels.png"
		fixtureImg := ReadFixtureRGBA(t, fixture)

		authenticated := requestDashboard(t, "gauge-panels", renderKey)
		AssertPixelDifference(t, fixtureImg, ReadRGBA(t, authenticated), 40_000)

		unauthenticated := requestDashboard(t, "gauge-panels", "")
		diff, err := CountPixelDifferences(fixtureImg, ReadRGBA(t, unauthenticated))
		require.NoError(t, err, "could not compare images")
		assert.Greater(t, diff, uint64(200_000), "a render without a render key should show the login page, not the dashboard")
	})
}
