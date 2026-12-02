package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountOperationsRequiresAdministrator(t *testing.T) {
	h := NewAccountOperationsHandler(nil)
	for _, method := range []gin.HandlerFunc{h.GetConfig, h.SaveConfig, h.Snapshot, h.Events, h.Recover} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		method(c)
		require.Equal(t, http.StatusForbidden, w.Code)
	}
}
