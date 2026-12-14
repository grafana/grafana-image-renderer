package service

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/grafana/chromedp"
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

type readinessExecutor struct {
	evaluate func(*runtime.EvaluateParams)
}

func (e readinessExecutor) Execute(_ context.Context, method string, params, result any) error {
	if method != runtime.CommandEvaluate {
		return fmt.Errorf("unexpected CDP command: %s", method)
	}
	e.evaluate(params.(*runtime.EvaluateParams))
	result.(*runtime.EvaluateReturns).Result = &runtime.RemoteObject{Type: runtime.TypeBoolean, Value: []byte("true")}
	return nil
}

func TestWaitForReadyPublishesActualDeadline(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		contextTimeout         time.Duration
		expectedDeadlineOffset time.Duration
		expectedError          error
	}{
		{name: "request override", expectedDeadlineOffset: 10 * time.Second, expectedError: ErrBrowserReadinessTimeout},
		{name: "earlier context deadline", contextTimeout: 5 * time.Second, expectedDeadlineOffset: 5 * time.Second, expectedError: context.DeadlineExceeded},
		{name: "later context deadline", contextTimeout: 30 * time.Second, expectedDeadlineOffset: 10 * time.Second, expectedError: ErrBrowserReadinessTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancelBrowser := chromedp.NewContext(t.Context())
				defer cancelBrowser()
				cfg := config.BrowserConfig{
					DefaultRequestConfig: config.RequestConfig{ReadinessTimeout: time.Minute},
					RequestConfigOverrides: []config.RequestConfigOverride{{
						Pattern: regexp.MustCompile(`^https://grafana\.example/`),
						Config:  config.RequestConfig{ReadinessTimeout: 10 * time.Second},
					}},
				}
				action := waitForReady(ctx, cfg, "https://grafana.example/d/report")
				time.Sleep(20 * time.Second)
				start := time.Now()
				deadline := start.Add(tc.expectedDeadlineOffset)
				if tc.contextTimeout > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.contextTimeout)
					defer cancel()
				}
				executor := readinessExecutor{evaluate: func(params *runtime.EvaluateParams) {
					time.Sleep(2 * time.Second)
					assert.Contains(t, params.Expression, "window.__grafanaImageRendererReadinessDeadline")
					assert.Contains(t, params.Expression, strconv.FormatInt(deadline.UnixMilli(), 10))
					assert.Contains(t, params.Expression, "grafana-image-renderer-readiness-deadline")
				}}
				err := action.Do(cdp.WithExecutor(ctx, executor))
				assert.ErrorIs(t, err, tc.expectedError)
				assert.Equal(t, deadline, time.Now())
			})
		})
	}
}

func TestWaitForReadyDoesNotPublishDeadline(t *testing.T) {
	for _, tc := range []struct {
		name         string
		timeout      time.Duration
		forcePolling bool
	}{
		{name: "forced polling", timeout: time.Second, forcePolling: true},
		{name: "unbounded zero timeout"},
		{name: "unbounded negative timeout", timeout: -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancelBrowser := chromedp.NewContext(t.Context())
				defer cancelBrowser()
				ctx, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				cfg := config.BrowserConfig{DefaultRequestConfig: config.RequestConfig{
					ReadinessTimeout:                tc.timeout,
					ForcePollingMode:                tc.forcePolling,
					ReadinessIterationInterval:      time.Millisecond,
					ReadinessDisableNetworkWait:     true,
					ReadinessDisableQueryWait:       true,
					ReadinessDisableDOMHashCodeWait: true,
				}}
				executor := readinessExecutor{evaluate: func(params *runtime.EvaluateParams) {
					assert.Equal(t, `!!window.__grafanaRenderBindingSupported`, params.Expression)
				}}
				err := waitForReady(ctx, cfg, "https://grafana.example/d/report").Do(cdp.WithExecutor(ctx, executor))
				if tc.forcePolling {
					assert.NoError(t, err)
				} else {
					assert.ErrorIs(t, err, context.DeadlineExceeded)
				}
			})
		})
	}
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
