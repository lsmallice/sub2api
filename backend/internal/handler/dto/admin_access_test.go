package dto

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserDTOReportsAdministratorPolicy(t *testing.T) {
	user := &service.User{ID: 41, Role: service.RoleAdmin}
	t.Setenv("SUB2API_ADMIN_ROLE_FULL_ACCESS", "false")
	require.Equal(t, "observer", UserFromService(user).AdminAccess)
	t.Setenv("SUB2API_ADMIN_ROLE_FULL_ACCESS", "true")
	require.Equal(t, "full", UserFromService(user).AdminAccess)
	require.Equal(t, "full", UserFromServiceAdmin(user).AdminAccess)
	user.Role = service.RoleUser
	require.Empty(t, UserFromService(user).AdminAccess)
}
