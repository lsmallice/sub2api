package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// A request needs model, stream, service_tier, reasoning.effort and the tools
// array. This compares the previous per-field gjson lookups with the shared
// top-level index on a 300 KB Codex-sized body. Rotating through more bodies
// than the per-request memo holds forces every iteration to build the index,
// which is what a fresh request pays.
func BenchmarkNativeSmartWSRequestFields(b *testing.B) {
	base := `{"input":"` + strings.Repeat("x", 300<<10) + `","model":"gpt-5","stream":true,"service_tier":"priority","reasoning":{"effort":"high"},"tools":[{"type":"function"},{"type":"web_search"}]}`
	bodies := make([][]byte, 8)
	for i := range bodies {
		bodies[i] = []byte(base)
	}
	previous := bodyTopMinBytes.Swap(1)
	b.Cleanup(func() { bodyTopMinBytes.Store(previous) })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	b.Run("gjson-per-field", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			body := bodies[i%len(bodies)]
			_ = gjson.GetBytes(body, "model").String()
			_ = gjson.GetBytes(body, "stream").Bool()
			_ = gjson.GetBytes(body, "service_tier").String()
			_ = gjson.GetBytes(body, "reasoning.effort").String()
			for _, tool := range gjson.GetBytes(body, "tools").Array() {
				_ = tool.Get("type").String()
			}
		}
	})
	b.Run("top-level-index", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			top := RequestBodyTop(c, bodies[i%len(bodies)])
			_ = nativeSmartWSRequestFieldsFrom(top)
			_ = nativeSmartWSHasSearch(top)
		}
	})
}
