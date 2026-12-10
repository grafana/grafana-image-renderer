package middleware_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/grafana-image-renderer/pkg/api/middleware"
	"github.com/grafana/grafana-image-renderer/pkg/traces"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestTracing(t *testing.T) {
	t.Parallel()

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux := http.NewServeMux()
	mux.Handle("GET /", okHandler)

	t.Run("without TracerProvider in context", func(t *testing.T) {
		t.Parallel()

		rec := httptest.NewRecorder()
		middleware := middleware.Recovery(mux)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)

		middleware.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "http status code on response")
	})

	t.Run("with no-op TracerProvider in context", func(t *testing.T) {
		t.Parallel()

		tracerProvider := noop.NewTracerProvider()
		ctx := traces.WithTracerProvider(t.Context(), tracerProvider)

		for range 5 {
			// re-registering the tracer shouldn't do anything bad.

			rec := httptest.NewRecorder()
			middleware := middleware.Recovery(mux)
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)

			middleware.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "http status code on response")
		}
	})
}

func TestTracingDoesNotRecordRenderKey(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	ctx, parent := provider.Tracer("test").Start(t.Context(), "parent")
	request := httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/render?renderKey=live-render-key&width=1200", nil)
	middleware.Tracing(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(httptest.NewRecorder(), request)
	parent.End()

	spans := recorder.Ended()
	require.Len(t, spans, 2) // parent and HTTP server span
	for _, span := range spans {
		require.NotContains(t, fmt.Sprint(span.Attributes()), "live-render-key")
		require.NotContains(t, fmt.Sprint(span.Events()), "live-render-key")
		require.NotContains(t, span.Name(), "live-render-key")
	}
}
