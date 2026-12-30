package service

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/network"
	"github.com/stretchr/testify/require"
)

func TestBrowserLogRedactorMatchesLongestEscapedPattern(t *testing.T) {
	t.Parallel()

	quotes := strings.Repeat(`"`, 4)
	escapedQuotes := strings.Repeat(`\"`, 4)
	redactor := browserLogRedactor(nil, map[string]string{
		"X-Test-First":  quotes + "end",
		"X-Test-Second": escapedQuotes,
	})

	require.Equal(t, "[REDACTED]", redactor.Replace(escapedQuotes+"end"))
}

func TestBrowserLogRedactorMergesOverlappingMatches(t *testing.T) {
	t.Parallel()

	redactor := browserLogRedactor(nil, map[string]string{
		"X-Test-Header": `"Bearer`,
		"Authorization": "Bearer synthetic-token",
	})
	frame := `{"value":"Bearer synthetic-token","name":"Authorization"}`

	require.Equal(t, `{"value":[REDACTED]","name":"Authorization"}`, redactor.Replace(frame))
}

func TestBrowserLogCallbackRedactsCredentials(t *testing.T) {
	t.Parallel()

	const key = "eyJ.synthetic.signature"
	cookies := []*network.SetCookieParams{
		{Name: "renderKey", Value: key},
		{Name: "testCookie", Value: "configured-cookie"},
	}
	redactor := browserLogRedactor(cookies, map[string]string{
		"X-Test-Header": `fake-token="value"`,
	})
	frame := []byte(`{"id":7,"method":"Network.setCookie","params":{"name":"renderKey","value":"eyJ.synthetic.signature","domain":"grafana.example"},"headers":{"Cookie":"renderKey=eyJ.synthetic.signature; testCookie=configured-cookie; session=keep-me","X-Test-Header":"fake-token=\"value\""}}`)

	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug, slog.LevelError} {
		t.Run(level.String(), func(t *testing.T) {
			t.Parallel()

			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
			callback := browserLogCallback(t.Context(), logger, level, "browser message", redactor)
			callback("-> %s", frame)

			require.NotContains(t, output.String(), key)
			require.NotContains(t, output.String(), "configured-cookie")
			require.NotContains(t, output.String(), "fake-token")
			require.Equal(t, 4, strings.Count(output.String(), "[REDACTED]"))
			require.Contains(t, output.String(), "grafana.example")
			require.Contains(t, output.String(), "session=keep-me")
		})
	}
}
