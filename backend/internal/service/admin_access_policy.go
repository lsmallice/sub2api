package service

import (
	"os"
	"strings"
)

// AdminRoleFullAccessEnabled is an installation policy, never a request option.
// It allows a fork to use role-based administration while retaining upstream's
// observer policy for deployments that have not opted in.
func AdminRoleFullAccessEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("SUB2API_ADMIN_ROLE_FULL_ACCESS")), "true")
}

func AdministratorAccessLevel(userID int64, role string) string {
	if userID <= 0 || role != RoleAdmin {
		return ""
	}
	if userID == 1 || AdminRoleFullAccessEnabled() {
		return "full"
	}
	return "observer"
}
