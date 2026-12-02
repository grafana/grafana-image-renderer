package service

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/shirou/gopsutil/v4/process"
)

var (
	MetricProcessMaxMemory = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "process_max_memory",
		ConstLabels: prometheus.Labels{
			"unit": "bytes",
		},
		Help: "Maximum memory used by the Chromium process in bytes. This is the max of all tracked processes.",
	})
	MetricProcessPeakMemoryAverage = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "process_peak_memory_avg",
		ConstLabels: prometheus.Labels{
			"unit": "bytes",
		},
		Help: "Peak memory used by the Chromium process in bytes. This is a slow-moving average of all tracked processes.",
	})
	MetricProcessPeakMemoryInstant = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "process_peak_memory",
		ConstLabels: prometheus.Labels{
			"unit": "bytes",
		},
		Help: "Peak memory used by any Chromium process in bytes. This is marked for every process.",
		Buckets: []float64{
			kibibyte,
			mibibyte,
			16 * mibibyte,
			32 * mibibyte,
			64 * mibibyte,
			128 * mibibyte,
			256 * mibibyte,
			368 * mibibyte,
			512 * mibibyte,
			768 * mibibyte,
			gibibyte,
			gibibyte + 512*mibibyte,
			2 * gibibyte,
			4 * gibibyte,
			6 * gibibyte,
			8 * gibibyte,
		},
	})
)

func init() {
	// Otherwise, the boot time is read from /proc/stat again for every process, every time we sample the process table.
	// It cannot change while we run.
	process.EnableBootTimeCache(true)
}

const (
	kibibyte = 1024
	mibibyte = 1024 * kibibyte
	gibibyte = 1024 * mibibyte
)

type ProcessStatService struct {
	cfg config.RateLimitConfig

	mu sync.Mutex
	// MaxMemory is the number of bytes a Chromium process uses at absolute max.
	// This is the max of all processes.
	MaxMemory int64
	// PeakMemory is the number of bytes a Chromium process uses at peak.
	// It is a slow-moving average of all values tracked.
	PeakMemory int64

	// trackedMu guards tracked and sampling.
	trackedMu sync.Mutex
	// tracked are the processes currently being sampled.
	tracked []*trackedProcess
	// sampling is true while the sampler goroutine runs. It stops itself once nothing is tracked.
	sampling bool

	log *slog.Logger
}

type trackedProcess struct {
	ctx        context.Context
	pid        int32
	peakMemory atomic.Int64
}

func NewProcessStatService(cfg config.RateLimitConfig) *ProcessStatService {
	return &ProcessStatService{
		cfg: cfg,
		log: slog.With("service", "process_stat"),
	}
}

// TrackProcess keeps track of the process' memory usage until it exits or the context is done.
//
// We need to track all child-processes alongside the main PID we're given.
// All tracked processes are sampled together by a single goroutine, which takes one snapshot of the process table per interval.
// Walking the process table separately for each tracked process (and each of its children) is very expensive on Linux, as every walk reads all of /proc.
func (p *ProcessStatService) TrackProcess(ctx context.Context, pid int32) {
	p.trackedMu.Lock()
	defer p.trackedMu.Unlock()

	p.tracked = append(p.tracked, &trackedProcess{ctx: ctx, pid: pid})
	if !p.sampling {
		p.sampling = true
		go p.sample()
	}
}

// sample runs until there are no more tracked processes.
func (p *ProcessStatService) sample() {
	ticker := time.NewTicker(p.cfg.TrackerInterval)
	defer ticker.Stop()

	for range ticker.C {
		p.trackedMu.Lock()
		if len(p.tracked) == 0 {
			p.sampling = false
			p.trackedMu.Unlock()
			return
		}
		tracked := slices.Clone(p.tracked)
		p.trackedMu.Unlock()

		tree, err := snapshotProcessTree(context.Background())
		if err != nil {
			p.log.Warn("failed to list processes", "err", err)
		}

		var finished []*trackedProcess
		for _, t := range tracked {
			if t.ctx.Err() != nil || err != nil || !tree.exists(t.pid) {
				finished = append(finished, t)
				continue
			}
			if mem := tree.memory(t.pid); mem > t.peakMemory.Load() {
				t.peakMemory.Store(mem)
			}
		}
		if len(finished) == 0 {
			continue
		}

		p.trackedMu.Lock()
		p.tracked = slices.DeleteFunc(p.tracked, func(t *trackedProcess) bool {
			return slices.Contains(finished, t)
		})
		p.trackedMu.Unlock()
		for _, t := range finished {
			p.record(t.peakMemory.Load())
		}
	}
}

// record stores the peak memory of a process that is no longer tracked.
func (p *ProcessStatService) record(peakMemory int64) {
	if peakMemory <= 0 {
		// The process was never sampled, e.g. because it exited before the first interval. We have nothing to say about it.
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.PeakMemory == 0 {
		p.PeakMemory = peakMemory
	} else {
		p.PeakMemory = (p.PeakMemory*(p.cfg.TrackerDecay-1) + peakMemory) / p.cfg.TrackerDecay
	}
	p.MaxMemory = max(p.MaxMemory, peakMemory)

	MetricProcessMaxMemory.Set(float64(p.MaxMemory))
	MetricProcessPeakMemoryAverage.Set(float64(p.PeakMemory))
	MetricProcessPeakMemoryInstant.Observe(float64(peakMemory))
}

// processTree is a point-in-time view of the parent-child relationships of all processes on the system.
type processTree struct {
	ctx      context.Context
	procs    map[int32]*process.Process
	children map[int32][]int32
}

func snapshotProcessTree(ctx context.Context) (processTree, error) {
	// We don't use process.ProcessesWithContext: it does several existence checks per process, which we don't need.
	pids, err := process.PidsWithContext(ctx)
	if err != nil {
		return processTree{}, err
	}

	tree := processTree{
		ctx:      ctx,
		procs:    make(map[int32]*process.Process, len(pids)),
		children: make(map[int32][]int32, len(pids)),
	}
	for _, pid := range pids {
		proc := &process.Process{Pid: pid}
		ppid, err := proc.PpidWithContext(ctx)
		if err != nil {
			// The process likely exited while we were listing. Skip it.
			continue
		}
		tree.procs[proc.Pid] = proc
		tree.children[ppid] = append(tree.children[ppid], proc.Pid)
	}
	return tree, nil
}

func (t processTree) exists(pid int32) bool {
	_, ok := t.procs[pid]
	return ok
}

// memory calculates the total memory used by a process and all its children.
// This is a best-effort function and may return partial results if processes exit while being queried, or are inaccessible to the current process.
// We don't return any errors, and silently will just return a bad value if this is the case. This is good _enough_ for our use case.
func (t processTree) memory(pid int32) int64 {
	proc, ok := t.procs[pid]
	if !ok {
		return 0
	}
	mem, err := proc.MemoryInfoWithContext(t.ctx)
	if err != nil {
		return 0
	}

	sum := int64(mem.RSS)
	for _, child := range t.children[pid] {
		if child == pid { // PID 0 may be listed as its own parent.
			continue
		}
		sum += t.memory(child)
	}
	return sum
}
