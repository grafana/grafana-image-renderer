package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/grafana/grafana-image-renderer/pkg/traces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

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
