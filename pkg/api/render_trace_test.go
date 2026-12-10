package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/grafana/grafana-image-renderer/pkg/traces"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRenderTraceDoesNotRecordRenderKey(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	ctx := traces.WithTracerProvider(t.Context(), provider)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/render?url=https%3A%2F%2Fgrafana.example%2Fdashboard&renderKey=live-render-key&domain=grafana.example&encoding=unsupported", nil)
	response := httptest.NewRecorder()
	HandleGetRender(nil, config.APIConfig{}).ServeHTTP(response, request)

	require.Equal(t, http.StatusBadRequest, response.Code)
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	require.Contains(t, fmt.Sprint(spans[0].Attributes()), "grafana.example")
	require.NotContains(t, fmt.Sprint(spans[0].Attributes()), "live-render-key")
	require.NotContains(t, fmt.Sprint(spans[0].Events()), "live-render-key")
}
