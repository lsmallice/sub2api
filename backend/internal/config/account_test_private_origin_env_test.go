//go:build unit

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadAccountTestPrivateOriginsFromEnv(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("SECURITY_URL_ALLOWLIST_ACCOUNT_TEST_PRIVATE_ORIGINS", "http://172.18.0.1:18095,https://[fd00::1]:8443")
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, []string{"http://172.18.0.1:18095", "https://[fd00::1]:8443"}, cfg.Security.URLAllowlist.AccountTestPrivateOrigins)
}
