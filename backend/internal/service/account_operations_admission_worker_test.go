package service

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/localreasoning"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type admissionWorkerTestRepository struct {
	job                  *AccountAdmissionProbeJob
	result               string
	completed            int
	completionContextErr error
}

func (r *admissionWorkerTestRepository) ClaimAccountAdmissionProbe(context.Context, string) (*AccountAdmissionProbeJob, error) {
	return r.job, nil
}
func (r *admissionWorkerTestRepository) CompleteAccountAdmissionProbe(ctx context.Context, job *AccountAdmissionProbeJob, outcome string) error {
	if job != r.job {
		return errors.New("job identity changed")
	}
	r.completed++
	r.result = outcome
	r.completionContextErr = ctx.Err()
	return nil
}

func TestAccountAdmissionWorkerRequiresTerminalAndCorrectAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, status, answer, want string
		err                        error
		cancel                     bool
	}{
		{name: "correct", status: "success", answer: `{"answer":42}`, want: "passed"},
		{name: "complete_wrong_answer", status: "success", answer: `{"answer":41}`, want: "failed"},
		{name: "partial_correct_answer", status: "error", answer: `{"answer":42}`, want: "inconclusive"},
		{name: "transport_error", err: errors.New("uncertain"), want: "inconclusive"},
		{name: "cancelled", status: "success", answer: `{"answer":42}`, cancel: true, want: "inconclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo := &admissionWorkerTestRepository{job: &AccountAdmissionProbeJob{AccountID: 12, Model: "frozen-model", EvidenceEpoch: 7}}
			worker := &AccountOperationsAdmissionWorker{repo: repo, owner: "replica", question: func() (localreasoning.Question, error) {
				return localreasoning.Question{Prompt: "test-prompt", Expected: `{"answer":42}`}, nil
			}, sample: func(probe context.Context, id int64, model, prompt string) (*ScheduledTestResult, error) {
				require.EqualValues(t, 12, id)
				require.Equal(t, "frozen-model", model)
				require.Equal(t, "test-prompt", prompt)
				require.True(t, isManagedAccountAdmissionProbe(probe))
				// The generic tester must not publish terminal success before the
				// worker has checked the answer. A nil repo would panic if it did.
				tester := &AccountTestService{accountOperations: NewAccountOperationsService(nil, nil, nil, nil)}
				tester.accountOperations.enabled.Store(true)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/test", nil).WithContext(probe)
				finish := tester.beginAccountOperationsProbe(c, &Account{ID: id, Type: AccountTypeOAuth, Platform: PlatformOpenAI}, "default")
				c.Set(localQualityTerminalKey, true)
				observeAccountOperationsProbeEvent(c, TestEvent{Type: "test_complete", Success: true})
				finish(nil)
				_, generic := c.Get(accountOperationsProbeKey)
				require.False(t, generic)
				if tc.cancel {
					cancel()
				}
				return &ScheduledTestResult{Status: tc.status, ResponseText: tc.answer}, tc.err
			}}
			worker.runOne(ctx)
			require.Equal(t, tc.want, repo.result)
			require.Equal(t, 1, repo.completed)
			require.NoError(t, repo.completionContextErr)
		})
	}
}
