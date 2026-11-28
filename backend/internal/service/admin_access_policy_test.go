package service

import "testing"

func TestAdministratorAccessLevel(t *testing.T) {
	for _, enabled := range []string{"false", "true"} {
		t.Run(enabled, func(t *testing.T) {
			t.Setenv("SUB2API_ADMIN_ROLE_FULL_ACCESS", enabled)
			for _, tc := range []struct {
				id         int64
				role, want string
			}{
				{1, RoleAdmin, "full"},
				{41, RoleAdmin, map[bool]string{true: "full", false: "observer"}[enabled == "true"]},
				{1, RoleUser, ""}, {41, RoleUser, ""}, {0, RoleAdmin, ""}, {-1, RoleAdmin, ""},
			} {
				if got := AdministratorAccessLevel(tc.id, tc.role); got != tc.want {
					t.Fatalf("id=%d role=%s: got %q, want %q", tc.id, tc.role, got, tc.want)
				}
			}
		})
	}
}
