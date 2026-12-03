package smartws

import (
	"strings"
	"testing"
)

// A large Codex request: one megabyte of tool/encrypted-history content plus the
// fields the adapter rewrites. The adapter may copy this body once; more than
// that is a per-request memory and CPU cost.
func BenchmarkPrepareMessage(b *testing.B) {
	body := []byte(`{"model":"gpt-5","stream":true,"service_tier":"priority","reasoning":{"effort":"high"},"input":[{"role":"user","content":"` + strings.Repeat("x", 1<<20) + `"}],"include":["reasoning.encrypted_content"]}`)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := PrepareMessage(body); !ok {
			b.Fatal("message rejected")
		}
	}
}

// Isolates the validation pass: PrepareMessage runs it before locating members.
func BenchmarkValidateJSON(b *testing.B) {
	body := []byte(`{"model":"gpt-5","stream":true,"service_tier":"priority","reasoning":{"effort":"high"},"input":[{"role":"user","content":"` + strings.Repeat("x", 1<<20) + `"}],"include":["reasoning.encrypted_content"]}`)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := validateJSON(body); err != nil {
			b.Fatal(err)
		}
	}
}
