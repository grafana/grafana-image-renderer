package middleware_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/grafana-image-renderer/pkg/api/middleware"
	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestRequestLogsRedactRenderKey(t *testing.T) {
	previousLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	tests := []struct {
		name         string
		handler      http.Handler
		wantStatus   int
		wantMessages []string
	}{
		{
			name: "completed request",
			handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}),
			wantStatus:   http.StatusOK,
			wantMessages: []string{"request complete"},
		},
		{
			name: "recovered panic",
			handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				panic("test panic")
			}),
			wantStatus:   http.StatusInternalServerError,
			wantMessages: []string{"request complete", "Request panicked"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))

			handler := middleware.Recovery(middleware.RequestLogger(config.APIConfig{}, tt.handler))
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
				"/render?width=1200&renderKey=live-render-key&url=https%3A%2F%2Fgrafana.example%2Fdashboard&render%4Bey=second-live-key&from=now-6h", nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			require.Equal(t, tt.wantStatus, response.Code)
			require.NotContains(t, output.String(), "live-render-key")
			require.NotContains(t, output.String(), "second-live-key")
			require.Equal(t, "live-render-key", request.URL.Query().Get("renderKey"))

			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			require.Len(t, lines, len(tt.wantMessages))
			for i, line := range lines {
				var record map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &record))
				require.Equal(t, tt.wantMessages[i], record["msg"])
				field := "uri"
				if tt.wantMessages[i] == "Request panicked" {
					field = "url"
				}
				loggedURL, ok := record[field].(map[string]any)
				require.True(t, ok, "logged URL should retain its structured fields")
				require.Equal(t, "/render", loggedURL["Path"])
				require.Equal(t,
					"width=1200&renderKey=%5BREDACTED%5D&url=https%3A%2F%2Fgrafana.example%2Fdashboard&render%4Bey=%5BREDACTED%5D&from=now-6h",
					loggedURL["RawQuery"])
			}
		})
	}
}
