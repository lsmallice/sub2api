package adminroutepolicy

import "testing"

func TestBetaOperationsRouteProtection(t *testing.T) {
	for _, tc := range []struct {
		method string
		path   string
		class  Class
	}{
		{"GET", "/account-suppliers", ClassSecretFree},
		{"GET", "/account-suppliers/:id/catalog", ClassSecretFree},
		{"POST", "/account-suppliers", ClassStepUpRequired},
		{"PUT", "/account-suppliers/:id", ClassStepUpRequired},
		{"GET", "/account-procurement/orders", ClassSecretFree},
		{"GET", "/account-procurement/budgets", ClassSecretFree},
		{"POST", "/account-procurement/orders", ClassStepUpRequired},
		{"POST", "/account-procurement/orders/:id/unblock", ClassStepUpRequired},
		{"PUT", "/account-procurement/config", ClassStepUpRequired},
		{"POST", "/account-procurement/rules", ClassStepUpRequired},
		{"PUT", "/account-procurement/rules/:id", ClassStepUpRequired},
		{"GET", "/account-operations/snapshot", ClassSecretFree},
		{"PUT", "/account-operations/config", ClassSecretFree},
		{"POST", "/account-operations/accounts/:id/recover", ClassSecretFree},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			got, classified := Resolve(tc.method, "/api/v1/admin"+tc.path)
			if !classified || got.Class != tc.class {
				t.Fatalf("classified=%v, class=%s, want %s", classified, got.Class, tc.class)
			}
			if got.Class == ClassMachineAllowlisted {
				t.Fatal("beta administration must not accept a machine credential")
			}
		})
	}
}
