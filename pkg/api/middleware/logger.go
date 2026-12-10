package middleware

import (
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/grafana/grafana-image-renderer/pkg/config"
)

func RequestLogger(apiConfig config.APIConfig, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lw := &loggingResponseWriter{w: w}
		defer func() {
			if len(apiConfig.APISilenceRequestLogPath) > 0 && slices.Contains(apiConfig.APISilenceRequestLogPath, r.URL.Path) {
				return
			}

			slog.InfoContext(r.Context(), "request complete",
				"method", r.Method,
				"mux_pattern", r.Pattern,
				"uri", requestURLForLog(r.URL),
				"status", lw.statusCode,
				"status_text", http.StatusText(lw.statusCode),
				"duration", time.Since(start),
				"response_size_bytes", lw.bytesWritten)
		}()
		h.ServeHTTP(lw, r)
	})
}

// requestURLForLog preserves query parameters while masking every renderKey value.
func requestURLForLog(u *url.URL) *url.URL {
	redacted := *u
	if u.RawQuery == "" {
		return &redacted
	}

	parts := strings.Split(u.RawQuery, "&")
	for i, part := range parts {
		rawKey, _, hasValue := strings.Cut(part, "=")
		if !hasValue {
			continue
		}
		key, err := url.QueryUnescape(rawKey)
		if err == nil && key == "renderKey" {
			parts[i] = rawKey + "=%5BREDACTED%5D"
		}
	}
	redacted.RawQuery = strings.Join(parts, "&")
	return &redacted
}

type loggingResponseWriter struct {
	w            http.ResponseWriter
	once         sync.Once
	statusCode   int
	bytesWritten int
}

var (
	_ http.ResponseWriter = (*loggingResponseWriter)(nil)
	_ http.Flusher        = (*loggingResponseWriter)(nil)
)

func (l *loggingResponseWriter) Header() http.Header {
	return l.w.Header()
}

func (l *loggingResponseWriter) WriteHeader(code int) {
	l.once.Do(func() {
		l.statusCode = code
	})
	l.w.WriteHeader(code)
}

func (l *loggingResponseWriter) Write(b []byte) (int, error) {
	l.once.Do(func() {
		l.statusCode = http.StatusOK
	})
	n, err := l.w.Write(b)
	l.bytesWritten += n
	return n, err
}

func (l *loggingResponseWriter) Flush() {
	if flusher, ok := l.w.(http.Flusher); ok {
		flusher.Flush()
	}
}
