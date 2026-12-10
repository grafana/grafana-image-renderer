package service

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/network"
	"github.com/stretchr/testify/require"
)

func TestBrowserLogCallbackRedactsRenderKey(t *testing.T) {
	t.Parallel()

	const key = "eyJ.synthetic.signature"
	cookies := []*network.SetCookieParams{
		{Name: "renderKey", Value: key},
		{Name: "session", Value: "keep-me"},
	}
	frame := []byte(`{"id":7,"method":"Network.setCookie","params":{"name":"renderKey","value":"eyJ.synthetic.signature","domain":"grafana.example"},"headers":{"Cookie":"renderKey=eyJ.synthetic.signature; session=keep-me"}}`)

	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug, slog.LevelError} {
		t.Run(level.String(), func(t *testing.T) {
			t.Parallel()

			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
			callback := browserLogCallback(t.Context(), logger, level, "browser message", cookies)
			callback("-> %s", frame)

			require.NotContains(t, output.String(), key)
			require.Equal(t, 2, strings.Count(output.String(), "[REDACTED]"))
			require.Contains(t, output.String(), "grafana.example")
			require.Contains(t, output.String(), "session=keep-me")
		})
	}
}
