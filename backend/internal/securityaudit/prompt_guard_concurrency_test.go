package securityaudit

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func guardPass() *NormalizedResult {
	return &NormalizedResult{Decision: EventPass, RiskLevel: RiskLow, Action: ActionAllow,
		ScannerScores: map[string]float64{}, ScannerEvidence: map[string]string{}}
}

func TestGuardEvaluatorReservesTimeForFailover(t *testing.T) {
	var calls []string
	scanner := PromptScannerFunc(func(ctx context.Context, endpoint ActiveEndpoint, _ string, _ []string) (*NormalizedResult, error) {
		calls = append(calls, endpoint.ID)
		if endpoint.ID == "primary" {
			<-ctx.Done()
			return nil, guardContextError(ctx)
		}
		return guardPass(), nil
	})
	g := newGuardEvaluator(scanner, nil, NewAtomicMetrics(), 2, 2)
	decision, err := g.Evaluate(context.Background(), guardConfig(
		ActiveEndpoint{ID: "primary", Enabled: true, TimeoutMS: 400, InputLimit: 100},
		ActiveEndpoint{ID: "backup", Enabled: true, TimeoutMS: 400, InputLimit: 100},
	), PromptSnapshot{ScanText: "hello", PromptLength: 5})
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, decision.Kind)
	require.Equal(t, []string{"primary", "backup"}, calls)
}

func TestGuardEvaluatorParallelChunksRemainBoundedAndComplete(t *testing.T) {
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var active, peak, calls atomic.Int32
	scanner := PromptScannerFunc(func(ctx context.Context, _ ActiveEndpoint, text string, _ []string) (*NormalizedResult, error) {
		calls.Add(1)
		if text == "first" {
			return guardPass(), nil
		}
		n := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		entered <- struct{}{}
		select {
		case <-release:
			return guardPass(), nil
		case <-ctx.Done():
			return nil, guardContextError(ctx)
		}
	})
	g := newGuardEvaluator(scanner, nil, NewAtomicMetrics(), 2, 16)
	done := make(chan error, 1)
	go func() {
		decision, err := g.Evaluate(context.Background(), guardConfig(
			ActiveEndpoint{ID: "node", Enabled: true, TimeoutMS: 3000, InputLimit: 5},
		), PromptSnapshot{ScanText: "first" + promptAuditPrioritySeparator + strings.Repeat("other", 8), PromptLength: 45})
		if err == nil && (decision.Kind != DecisionAllow || decision.Result.ChunkTotal != 9) {
			err = context.Canceled
		}
		done <- err
	}()
	for i := 0; i < guardChunkConcurrency; i++ {
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("remaining chunks did not run concurrently")
		}
	}
	require.Equal(t, int32(guardChunkConcurrency), peak.Load())
	select {
	case <-done:
		t.Fatal("evaluation returned before all chunks completed")
	default:
	}
	close(release)
	require.NoError(t, <-done)
	require.Equal(t, int32(9), calls.Load())
	require.Zero(t, active.Load())
}

func TestGuardEvaluatorFanoutWaitsForNodeCapacity(t *testing.T) {
	var calls, active, peak atomic.Int32
	scanner := PromptScannerFunc(func(ctx context.Context, _ ActiveEndpoint, _ string, _ []string) (*NormalizedResult, error) {
		calls.Add(1)
		n := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		select {
		case <-time.After(5 * time.Millisecond):
			return guardPass(), nil
		case <-ctx.Done():
			return nil, guardContextError(ctx)
		}
	})
	g := newGuardEvaluator(scanner, nil, NewAtomicMetrics(), 2, 1)
	d, err := g.Evaluate(context.Background(), guardConfig(
		ActiveEndpoint{ID: "node", Enabled: true, TimeoutMS: 3000, InputLimit: 3},
	), PromptSnapshot{ScanText: strings.Repeat("abc", 9), PromptLength: 27})
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, d.Kind)
	require.Equal(t, int32(9), calls.Load())
	require.Equal(t, int32(1), peak.Load())
}

func TestGuardChunksBlockCancelsSiblingsWithoutAllowingPartialResult(t *testing.T) {
	entered := make(chan struct{})
	results, err := scanGuardChunks(context.Background(), 3, func(ctx context.Context, index int, _ bool) (*NormalizedResult, error) {
		switch index {
		case 0:
			return guardPass(), nil
		case 1:
			<-entered
			return &NormalizedResult{Action: ActionBlock}, nil
		default:
			close(entered)
			<-ctx.Done()
			return nil, guardContextError(ctx)
		}
	})
	require.NoError(t, err)
	require.Len(t, results, 2)
	require.Equal(t, ActionBlock, results[1].Action)
}

func TestGuardFanoutCanUseAvailableBackupWhilePrimaryRemainsBusy(t *testing.T) {
	g := newGuardEvaluator(PromptScannerFunc(func(_ context.Context, endpoint ActiveEndpoint, _ string, _ []string) (*NormalizedResult, error) {
		r := guardPass()
		r.GuardEndpointID = endpoint.ID
		return r, nil
	}), nil, NewAtomicMetrics(), 2, 1)
	primary, backup := g.nodeSemaphore("primary"), g.nodeSemaphore("backup")
	primary <- struct{}{}
	backup <- struct{}{}
	defer g.releaseNode(primary)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan *NormalizedResult, 1)
	go func() {
		r, _ := g.scanChunkWithCapacity(ctx, guardConfig(), []ActiveEndpoint{
			{ID: "primary", TimeoutMS: 1000}, {ID: "backup", TimeoutMS: 1000},
		}, "hello", true)
		done <- r
	}()
	g.releaseNode(backup)
	r := <-done
	require.NotNil(t, r)
	require.Equal(t, "backup", r.GuardEndpointID)
}

func TestGuardChunksCancellationNeverReturnsAllow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var active atomic.Int32
	results, err := scanGuardChunks(ctx, 5, func(ctx context.Context, index int, _ bool) (*NormalizedResult, error) {
		if index == 0 {
			return guardPass(), nil
		}
		active.Add(1)
		defer active.Add(-1)
		cancel()
		<-ctx.Done()
		return nil, guardContextError(ctx)
	})
	require.Error(t, err)
	require.Nil(t, results)
	require.Zero(t, active.Load())
}

func TestWorkerReloadsConfigurationBetweenQueuedJobs(t *testing.T) {
	cfg := &fakeConfigStore{cfg: asyncConfig(), active: true}
	repo := &fakeJobRepository{claimQueue: []*Job{{ID: 1}, {ID: 2}, {ID: 3}}}
	payload := &fakePayloadStore{values: map[int64]string{1: "hi", 2: "hi", 3: "hi"}}
	var seen []string
	scanner := PromptScannerFunc(func(_ context.Context, endpoint ActiveEndpoint, _ string, _ []string) (*NormalizedResult, error) {
		seen = append(seen, endpoint.ID)
		if len(seen) == 1 {
			cfg.cfg.Endpoints[0].ID = "replacement"
		} else {
			cfg.cfg.WorkerCount = 0
		}
		return guardPass(), nil
	})
	runner := NewRunner(cfg, repo, payload, scanner, NewAtomicMetrics())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner.wg.Add(1)
	go runner.worker(ctx, 0)
	require.Eventually(t, func() bool {
		repo.mu.Lock()
		defer repo.mu.Unlock()
		return repo.completeCount == 2
	}, 2*time.Second, 5*time.Millisecond)
	cancel()
	runner.wg.Wait()
	require.Equal(t, []string{"guard", "replacement"}, seen)
	require.Len(t, repo.claimQueue, 1)
	require.Equal(t, int64(3), repo.claimQueue[0].ID)
}
