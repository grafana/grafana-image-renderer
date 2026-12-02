package service

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/grafana/chromedp"
	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"
)

var MetricBrowserReuseRetired = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "browser_reuse_retired_total",
	Help: "How many reused browsers have been retired, and why? Only applies when browser reuse is enabled.",
}, []string{"reason"})

const (
	retireReasonMaxRenders = "max_renders"
	retireReasonIdle       = "idle"
	retireReasonCrashed    = "crashed"
	retireReasonShutdown   = "shutdown"
)

// browserPool keeps a browser running between renders, such that a render only needs to open a new tab rather than launch an entire browser.
//
// Every tab is opened in a new browser context (like an incognito window), which is disposed when the render is done.
// This means renders never share cookies, storage, or caches; they only share the browser process.
//
// A browser is retired (and a new one launched on demand) once it has served the configured number of renders, it has been idle for too long, or it crashed.
// Retired browsers are stopped once their last render completes.
type browserPool struct {
	svc *BrowserService
	cfg config.BrowserReuseConfig
	// launch starts a new browser. It is a field so tests can replace it.
	launch func(context.Context) (*pooledBrowser, error)

	mu sync.Mutex
	// current is the browser that new renders are assigned to. It is nil if none is running.
	current *pooledBrowser
	closed  bool
}

type pooledBrowser struct {
	// ctx is the chromedp context of the browser. It is cancelled when the browser is stopped or the connection to it is lost.
	ctx context.Context
	// stop stops the browser and cleans up after it. It is safe to call multiple times.
	stop func()

	// The following fields are guarded by browserPool.mu.

	renders   int
	inflight  int
	retired   bool
	idleTimer *time.Timer
}

func newBrowserPool(svc *BrowserService, cfg config.BrowserReuseConfig) *browserPool {
	p := &browserPool{svc: svc, cfg: cfg}
	p.launch = p.launchBrowser
	return p
}

// newTab opens a new tab in an isolated browser context on a running browser, launching one if necessary.
//
// The returned context carries the values of ctx (e.g. tracing) and is cancelled when ctx is, or when the browser goes away.
// The caller must call the returned release function once it is done with the tab.
func (p *browserPool) newTab(ctx context.Context) (context.Context, func(), error) {
	browser, err := p.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}

	tabCtx, cancelTab := chromedp.NewContext(tabParentContext{Context: ctx, browser: browser.ctx}, chromedp.WithNewBrowserContext())
	// If the browser crashes, there is nobody left to answer our commands; don't wait for the request to time out.
	stopAfterFunc := context.AfterFunc(browser.ctx, cancelTab)
	release := func() {
		stopAfterFunc()
		cancelTab() // closes the tab and disposes its browser context
		p.release(browser)
	}
	return tabCtx, release, nil
}

func (p *browserPool) acquire(ctx context.Context) (*pooledBrowser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return nil, fmt.Errorf("browser pool is closed")
	}

	if b := p.current; b != nil {
		if b.ctx.Err() != nil {
			p.retireLocked(b, retireReasonCrashed)
		} else if b.renders >= p.cfg.MaxRenders {
			p.retireLocked(b, retireReasonMaxRenders)
		}
	}
	if p.current == nil {
		// We hold the lock while launching, so concurrent renders wait for this browser rather than launching their own.
		b, err := p.launch(ctx)
		if err != nil {
			return nil, err
		}
		p.current = b
	}

	b := p.current
	b.renders++
	b.inflight++
	if b.idleTimer != nil {
		b.idleTimer.Stop()
		b.idleTimer = nil
	}
	return b, nil
}

func (p *browserPool) release(b *pooledBrowser) {
	p.mu.Lock()
	defer p.mu.Unlock()

	b.inflight--
	if b.ctx.Err() != nil {
		p.retireLocked(b, retireReasonCrashed)
	}
	if b.inflight > 0 {
		return
	}
	if b.retired {
		go b.stop()
		return
	}
	if p.cfg.IdleTimeout > 0 {
		b.idleTimer = time.AfterFunc(p.cfg.IdleTimeout, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if b.inflight == 0 && !b.retired {
				p.retireLocked(b, retireReasonIdle)
			}
		})
	}
}

// retireLocked stops assigning renders to the browser, and stops it once it has no more renders in flight.
// The caller must hold p.mu.
func (p *browserPool) retireLocked(b *pooledBrowser, reason string) {
	if b.retired {
		return
	}
	b.retired = true
	if p.current == b {
		p.current = nil
	}
	if b.idleTimer != nil {
		b.idleTimer.Stop()
		b.idleTimer = nil
	}
	MetricBrowserReuseRetired.WithLabelValues(reason).Inc()
	p.svc.log.Debug("retiring reused browser", "reason", reason, "renders", b.renders, "inflight", b.inflight)
	if b.inflight == 0 {
		// Stopping waits for the browser to exit; don't hold the lock for that.
		go b.stop()
	}
}

// launchBrowser starts a new browser. The browser is not tied to ctx: it outlives the render that caused it to launch.
func (p *browserPool) launchBrowser(ctx context.Context) (*pooledBrowser, error) {
	tracer := tracer(ctx)
	ctx, span := tracer.Start(ctx, "browserPool.launch")
	defer span.End()

	chromiumCwd, err := os.MkdirTemp("", "")
	if err != nil {
		return nil, fmt.Errorf("failed to create temporary directory for browser CWD: %w", err)
	}

	// The browser must survive the request that launched it, so it doesn't use the request's cancellation.
	// Nor does it use the request's trace: the browser's logs would otherwise all be attributed to that one request.
	browserParent := trace.ContextWithSpanContext(context.WithoutCancel(ctx), trace.SpanContext{})

	// Per-request settings (e.g. time-zone and viewport) are applied to each tab instead, so we launch with the defaults.
	allocatorOptions, err := p.svc.createAllocatorOptions(browserParent, p.svc.cfg, "", chromiumCwd)
	if err != nil {
		_ = os.RemoveAll(chromiumCwd)
		return nil, fmt.Errorf("failed to create allocator options: %w", err)
	}
	allocatorCtx, cancelAllocator := chromedp.NewExecAllocator(browserParent, allocatorOptions...)
	browserCtx, cancelBrowser := chromedp.NewContext(allocatorCtx, browserLoggers(browserParent, p.svc.log))

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancelBrowser()
			cancelAllocator()
			_ = os.RemoveAll(chromiumCwd)
			MetricBrowserInstancesActive.Dec()
		})
	}

	MetricBrowserInstancesActive.Inc()
	// Running no actions just starts the browser.
	if err := chromedp.Run(browserCtx); err != nil {
		stop()
		return nil, fmt.Errorf("failed to start browser: %w", err)
	}
	p.svc.log.Debug("launched reused browser")
	return &pooledBrowser{ctx: browserCtx, stop: stop}, nil
}

// close stops all browsers. Renders in flight are aborted.
func (p *browserPool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.closed = true
	if b := p.current; b != nil {
		p.retireLocked(b, retireReasonShutdown)
		// Unlike other retirements, we don't wait for renders in flight to finish.
		go b.stop()
	}
}

// tabParentContext is the parent context of a tab on a reused browser.
// Its cancellation, deadline, and values come from the request, except for chromedp's own values (i.e. which browser to use), which come from the browser's context.
// This is needed because chromedp only finds the browser through context values, but the browser outlives any single request.
type tabParentContext struct {
	context.Context
	browser context.Context
}

func (c tabParentContext) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.browser.Value(key)
}
