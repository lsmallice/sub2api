package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/localreasoning"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type admissionSampleAccountRepository struct {
	AccountRepository
	account *Account
}

func (r *admissionSampleAccountRepository) GetByID(context.Context, int64) (*Account, error) {
	return r.account, nil
}

type admissionSampleRepository struct {
	AccountOperationsRepository
	admissionWorkerTestRepository
	genericProofs int
}

func (r *admissionSampleRepository) RecordOutcome(context.Context, AccountOperationsOutcome) error {
	r.genericProofs++
	return nil
}

type admissionSampleUpstream struct {
	HTTPUpstream
	request func(*http.Request) (*http.Response, error)
}

func (u *admissionSampleUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.request(req)
}

type admissionCancelReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r *admissionCancelReader) Read(p []byte) (int, error) {
	r.cancel()
	return r.Reader.Read(p)
}

func TestAccountAdmissionWorkerRealSampleDoesNotPublishPrematureEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		terminal, cancel bool
	}{
		{name: "complete_correct", text: "42", terminal: true, want: "passed"},
		{name: "complete_wrong", text: "41", terminal: true, want: "failed"},
		{name: "partial_correct", text: "42", want: "inconclusive"},
		{name: "cancelled", text: "42", terminal: true, cancel: true, want: "inconclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			repo := &admissionSampleRepository{admissionWorkerTestRepository: admissionWorkerTestRepository{job: &AccountAdmissionProbeJob{AccountID: 42, Model: "gpt-test", EvidenceEpoch: 2}}}
			ops := NewAccountOperationsService(repo, nil, nil, nil)
			ops.enabled.Store(true)
			account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "local-fake-token"}, Extra: map[string]any{AccountOperationsAdmissionKey: map[string]any{"token": "test-token", "phase": "awaiting_verification", "model": "gpt-test"}}}
			calls := 0
			upstream := &admissionSampleUpstream{request: func(req *http.Request) (*http.Response, error) {
				calls++
				require.True(t, isManagedAccountAdmissionProbe(req.Context()), "managed probe context must reach the actual HTTP request")
				stream := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"" + tc.text + "\"}\n\n"
				if tc.terminal {
					stream += "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
				}
				var reader io.Reader = strings.NewReader(stream)
				if tc.cancel {
					reader = &admissionCancelReader{Reader: reader, cancel: cancel}
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(reader)}, nil
			}}
			tester := &AccountTestService{accountRepo: &admissionSampleAccountRepository{account: account}, httpUpstream: upstream, accountOperations: ops}
			worker := NewAccountOperationsAdmissionWorker(repo, tester)
			require.NotNil(t, worker)
			worker.question = func() (localreasoning.Question, error) {
				return localreasoning.Question{Prompt: "Return 42", Expected: "42"}, nil
			}
			worker.runOne(ctx)
			require.Equal(t, 1, calls)
			require.Zero(t, repo.genericProofs, "generic terminal events cannot publish reusable success before answer validation")
			require.Equal(t, 1, repo.completed)
			require.Equal(t, tc.want, repo.result)
			require.NoError(t, repo.completionContextErr)
		})
	}
}
