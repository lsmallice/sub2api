package service

import (
	"context"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/localreasoning"
	"github.com/google/uuid"
)

type managedAccountAdmissionProbeKey struct{}

func isManagedAccountAdmissionProbe(ctx context.Context) bool {
	value, _ := ctx.Value(managedAccountAdmissionProbeKey{}).(bool)
	return value
}

type AccountAdmissionProbeJob struct {
	AccountID      int64
	Owner          string
	Fence          int64
	Token          string
	Model          string
	Identity       string
	StartedAt      time.Time
	EvidenceEpoch  int64
	FailureVersion int64
}

// Account operations alone owns these jobs. Procurement can deliver credentials,
// but cannot produce successful health evidence or release this quarantine.
type AccountAdmissionProbeRepository interface {
	ClaimAccountAdmissionProbe(context.Context, string) (*AccountAdmissionProbeJob, error)
	CompleteAccountAdmissionProbe(context.Context, *AccountAdmissionProbeJob, string) error
}

type AccountOperationsAdmissionWorker struct {
	repo     AccountAdmissionProbeRepository
	sample   func(context.Context, int64, string, string) (*ScheduledTestResult, error)
	question func() (localreasoning.Question, error)
	owner    string
	mu       sync.Mutex
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func NewAccountOperationsAdmissionWorker(repo AccountOperationsRepository, tester *AccountTestService) *AccountOperationsAdmissionWorker {
	jobs, ok := repo.(AccountAdmissionProbeRepository)
	if !ok || tester == nil {
		return nil
	}
	return &AccountOperationsAdmissionWorker{repo: jobs, owner: uuid.NewString(), sample: func(ctx context.Context, id int64, model, prompt string) (*ScheduledTestResult, error) {
		return runLocalQualitySample(ctx, tester, id, model, prompt)
	}}
}

func (w *AccountOperationsAdmissionWorker) Start() {
	if w == nil || w.repo == nil || w.sample == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.runOne(ctx)
			}
		}
	}()
}

func (w *AccountOperationsAdmissionWorker) Stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
		w.wg.Wait()
	}
}

func (w *AccountOperationsAdmissionWorker) runOne(ctx context.Context) {
	query, cancel := context.WithTimeout(ctx, 3*time.Second)
	job, err := w.repo.ClaimAccountAdmissionProbe(query, w.owner)
	cancel()
	if err != nil || job == nil {
		return
	}
	outcome := "inconclusive"
	generate := w.question
	if generate == nil {
		generate = func() (localreasoning.Question, error) { return localreasoning.Generate(nil) }
	}
	question, err := generate()
	if err == nil {
		// A terminal test event is not enough: generic tester evidence stays
		// suppressed until both protocol completion and answer validation pass.
		probe, stop := context.WithTimeout(context.WithValue(ctx, managedAccountAdmissionProbeKey{}, true), 90*time.Second)
		result, sampleErr := w.sample(probe, job.AccountID, job.Model, question.Prompt)
		if sampleErr == nil && probe.Err() == nil && result != nil && result.Status == "success" {
			outcome = "failed"
			if localreasoning.Matches(question, result.ResponseText) {
				outcome = "passed"
			}
		}
		stop()
	}
	if ctx.Err() != nil {
		outcome = "inconclusive"
	}
	save, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	// A lost acknowledgement is safe: the fenced commit either consumed the
	// quarantine token or leaves the job eligible after its lease expires.
	_ = w.repo.CompleteAccountAdmissionProbe(save, job, outcome)
}
