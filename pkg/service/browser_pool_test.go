package service

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBrowser stands in for a launched browser, recording whether it was stopped.
type fakeBrowser struct {
	*pooledBrowser
	crash   context.CancelFunc
	stopped atomic.Bool
}

// newTestPool returns a pool whose browsers are fakes. Every launched browser is appended to the returned slice.
func newTestPool(t *testing.T, cfg config.BrowserReuseConfig) (*browserPool, *[]*fakeBrowser) {
	t.Helper()

	launched := &[]*fakeBrowser{}
	pool := newBrowserPool(&BrowserService{log: slog.Default()}, cfg)
	pool.launch = func(context.Context) (*pooledBrowser, error) {
		ctx, cancel := context.WithCancel(t.Context())
		fake := &fakeBrowser{crash: cancel}
		fake.pooledBrowser = &pooledBrowser{ctx: ctx, stop: func() {
			fake.stopped.Store(true)
			cancel()
		}}
		*launched = append(*launched, fake)
		return fake.pooledBrowser, nil
	}
	return pool, launched
}

func TestBrowserPool_ReplacesBrowserAfterMaxRenders(t *testing.T) {
	t.Parallel()

	pool, launched := newTestPool(t, config.BrowserReuseConfig{MaxRenders: 2})

	first, err := pool.acquire(t.Context())
	require.NoError(t, err)
	second, err := pool.acquire(t.Context())
	require.NoError(t, err)
	assert.Same(t, first, second, "renders up to the limit should share a browser")
	require.Len(t, *launched, 1)

	third, err := pool.acquire(t.Context())
	require.NoError(t, err)
	assert.NotSame(t, first, third, "the limit should cause a new browser to be launched")
	require.Len(t, *launched, 2)

	pool.release(first)
	assert.False(t, (*launched)[0].stopped.Load(), "a retired browser must not be stopped while it still has renders in flight")
	pool.release(second)
	assert.Eventually(t, (*launched)[0].stopped.Load, time.Second, time.Millisecond, "a retired browser should be stopped once its last render is done")

	pool.release(third)
	assert.False(t, (*launched)[1].stopped.Load(), "the current browser should keep running")
}

func TestBrowserPool_StopsIdleBrowser(t *testing.T) {
	t.Parallel()

	pool, launched := newTestPool(t, config.BrowserReuseConfig{MaxRenders: 100, IdleTimeout: 10 * time.Millisecond})

	b, err := pool.acquire(t.Context())
	require.NoError(t, err)
	pool.release(b)
	assert.Eventually(t, (*launched)[0].stopped.Load, time.Second, time.Millisecond, "an idle browser should be stopped")

	b, err = pool.acquire(t.Context())
	require.NoError(t, err)
	assert.NotSame(t, (*launched)[0].pooledBrowser, b, "a new browser should be launched after the idle one was stopped")
	pool.release(b)
}

func TestBrowserPool_IdleTimerIsCancelledByNewRender(t *testing.T) {
	t.Parallel()

	pool, launched := newTestPool(t, config.BrowserReuseConfig{MaxRenders: 100, IdleTimeout: 50 * time.Millisecond})

	b, err := pool.acquire(t.Context())
	require.NoError(t, err)
	pool.release(b)
	b, err = pool.acquire(t.Context())
	require.NoError(t, err)

	time.Sleep(100 * time.Millisecond)
	assert.False(t, (*launched)[0].stopped.Load(), "a browser with a render in flight is not idle")
	pool.release(b)
}

func TestBrowserPool_ReplacesCrashedBrowser(t *testing.T) {
	t.Parallel()

	pool, launched := newTestPool(t, config.BrowserReuseConfig{MaxRenders: 100})

	crashed, err := pool.acquire(t.Context())
	require.NoError(t, err)
	(*launched)[0].crash()

	replacement, err := pool.acquire(t.Context())
	require.NoError(t, err)
	assert.NotSame(t, crashed, replacement, "a crashed browser must not receive new renders")

	pool.release(crashed)
	assert.Eventually(t, (*launched)[0].stopped.Load, time.Second, time.Millisecond, "a crashed browser should be cleaned up")
	pool.release(replacement)
}

func TestBrowserPool_CleansUpCrashedBrowserWithoutNewRenders(t *testing.T) {
	t.Parallel()

	// No idle timeout, so only crash detection can clean up the browser.
	pool, launched := newTestPool(t, config.BrowserReuseConfig{MaxRenders: 100})

	b, err := pool.acquire(t.Context())
	require.NoError(t, err)
	(*launched)[0].crash()
	pool.release(b)
	assert.Eventually(t, (*launched)[0].stopped.Load, time.Second, time.Millisecond, "a crashed browser should be cleaned up once its renders are done")
}

func TestBrowserPool_Close(t *testing.T) {
	t.Parallel()

	pool, launched := newTestPool(t, config.BrowserReuseConfig{MaxRenders: 100})

	b, err := pool.acquire(t.Context())
	require.NoError(t, err)
	pool.close()
	assert.Eventually(t, (*launched)[0].stopped.Load, time.Second, time.Millisecond, "closing should stop browsers even with renders in flight")

	_, err = pool.acquire(t.Context())
	assert.Error(t, err, "a closed pool should not launch new browsers")
	pool.release(b)
}

func TestTabParentContext(t *testing.T) {
	t.Parallel()

	type key string
	browser := context.WithValue(context.Background(), key("browser"), "from browser")
	browser = context.WithValue(browser, key("shared"), "from browser")
	request, cancel := context.WithCancel(context.WithValue(t.Context(), key("shared"), "from request"))

	ctx := tabParentContext{Context: request, browser: browser}
	assert.Equal(t, "from browser", ctx.Value(key("browser")), "values only on the browser should be found")
	assert.Equal(t, "from request", ctx.Value(key("shared")), "the request's values take precedence")

	child, cancelChild := context.WithCancel(ctx)
	defer cancelChild()
	cancel()
	select {
	case <-child.Done():
	case <-time.After(time.Second):
		t.Fatal("cancelling the request should cancel the tab")
	}
}
