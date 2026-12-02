package service

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessStatService_TrackProcess(t *testing.T) {
	t.Parallel()

	svc := NewProcessStatService(config.RateLimitConfig{
		TrackerDecay:    1,
		TrackerInterval: 5 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(t.Context())
	svc.TrackProcess(ctx, int32(os.Getpid()))
	require.Eventually(t, func() bool {
		svc.trackedMu.Lock()
		defer svc.trackedMu.Unlock()
		return len(svc.tracked) == 1 && svc.tracked[0].peakMemory.Load() > 0
	}, 5*time.Second, 5*time.Millisecond, "process should be sampled")
	cancel()

	require.Eventually(t, func() bool {
		svc.trackedMu.Lock()
		defer svc.trackedMu.Unlock()
		return !svc.sampling && len(svc.tracked) == 0
	}, 5*time.Second, 5*time.Millisecond, "sampler should stop once nothing is tracked")

	svc.mu.Lock()
	defer svc.mu.Unlock()
	assert.Positive(t, svc.PeakMemory, "peak memory should be recorded")
	assert.Equal(t, svc.PeakMemory, svc.MaxMemory, "with a single sample, max and peak should be equal")
}

func TestProcessStatService_TrackProcess_ExitedProcess(t *testing.T) {
	t.Parallel()

	svc := NewProcessStatService(config.RateLimitConfig{
		TrackerDecay:    1,
		TrackerInterval: 5 * time.Millisecond,
	})

	// A PID that is (practically) never in use. The service should drop it without recording anything.
	svc.TrackProcess(t.Context(), 1<<30)

	require.Eventually(t, func() bool {
		svc.trackedMu.Lock()
		defer svc.trackedMu.Unlock()
		return !svc.sampling && len(svc.tracked) == 0
	}, 5*time.Second, 5*time.Millisecond, "sampler should stop once nothing is tracked")

	svc.mu.Lock()
	defer svc.mu.Unlock()
	assert.Zero(t, svc.PeakMemory, "nothing should be recorded for a process that never existed")
}

func TestProcessTree_MemoryIncludesChildren(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("relies on a `sleep` binary and Linux process accounting")
	}

	child := exec.CommandContext(t.Context(), "sleep", "30")
	require.NoError(t, child.Start(), "failed to start child process")
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})

	self, childPid := int32(os.Getpid()), int32(child.Process.Pid)
	var tree processTree
	var childMemory int64
	// Right after starting, the child may still be replacing its memory with the new program's; it reports no memory until done.
	require.Eventually(t, func() bool {
		var err error
		tree, err = snapshotProcessTree(t.Context())
		require.NoError(t, err, "failed to snapshot process tree")
		childMemory = tree.memory(childPid)
		return childMemory > 0
	}, 5*time.Second, time.Millisecond, "child should use some memory")

	require.True(t, tree.exists(self), "own process should be in the tree")
	assert.Contains(t, tree.children[self], childPid, "child should be listed under its parent")
	assert.Greater(t, tree.memory(self), childMemory, "parent's memory should include its child's")
}
