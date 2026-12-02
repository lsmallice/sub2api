package service

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// Port the nonexecution proof from King 1303d031 openai_smart_ws_rate_limit.go.
// Acceptance, usage (even zero/null/unknown), output and unknown errors are
// sticky. This intentionally excludes King's HTTP pre-output recovery and its
// generic numeric-5xx shortcut: neither proves that execution never started.
func (a *nativeSmartWSAttempt) observeExecutionLocked(root gjson.Result, controlWithWork bool) {
	if a.replayUnsafe {
		return
	}
	if controlWithWork || nativeSmartWSResponseIdentity(root) || nativeSmartWSPayloadHasWork(root) {
		a.replayUnsafe = true
		return
	}
	switch root.Get("type").String() {
	case "error", "response.failed":
		a.replayUnsafe = !nativeSmartWSExplicitRejection(root)
	case "codex.rate_limits", "codex.response.metadata", "responsesapi.websocket_timing", "keepalive":
		// Connection metadata alone does not acknowledge a generation.
	default:
		// response.created/queued/in_progress acknowledge acceptance even
		// without visible text. Unknown events cannot establish rejection.
		a.replayUnsafe = true
	}
}

func nativeSmartWSResponseIdentity(root gjson.Result) bool {
	return root.Get("response.id").String() != "" || root.Get("response_id").String() != "" ||
		(root.Get("status").Exists() && root.Get("id").String() != "")
}

func nativeSmartWSPayloadHasWork(root gjson.Result) bool {
	for _, envelope := range []gjson.Result{root, root.Get("response"), root.Get("error"), root.Get("response.error")} {
		for _, key := range []string{"usage", "item", "part", "content", "delta", "encrypted_content", "tool_calls", "call_id", "arguments", "output_text", "refusal", "result"} {
			if envelope.Get(key).Exists() {
				return true
			}
		}
		if output := envelope.Get("output"); output.Exists() && (!output.IsArray() || output.Get("#").Int() > 0) {
			return true
		}
	}
	return false
}

func nativeSmartWSExplicitRejection(root gjson.Result) bool {
	if !root.IsObject() || !gjson.Valid(root.Raw) || nativeSmartWSResponseIdentity(root) || nativeSmartWSPayloadHasWork(root) {
		return false
	}
	if typ := root.Get("type").String(); typ != "error" && typ != "response.failed" {
		return false
	}
	if status := root.Get("response.status").String(); status != "" && status != "failed" {
		return false
	}
	if status := root.Get("status"); status.Type == gjson.String && status.String() != "" && status.String() != "failed" {
		return false
	}
	found := false
	for _, path := range []string{"error.code", "error.type", "response.error.code", "response.error.type"} {
		value := root.Get(path)
		if value.Exists() && value.Type != gjson.String {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(value.String())) {
		case "":
		case "rate_limit_exceeded", "route_rate_limit_exceeded", "rate_limit_error", "usage_limit_reached", "insufficient_quota",
			"server_is_overloaded", "slow_down", "service_unavailable", "service_unavailable_error":
			found = true
		case "server_error":
			// The broad category is allowed only beside this same error's
			// explicit capacity code, never as standalone rejection evidence.
			if !strings.HasSuffix(path, ".type") || !nativeSmartWSCapacityRejectionCode(root.Get(strings.TrimSuffix(path, ".type")+".code").String()) {
				return false
			}
		default:
			// Mixed policy/client/unknown errors cannot be reclassified by
			// a later rate-limit type, status or message keyword.
			return false
		}
	}
	return found
}

func nativeSmartWSCapacityRejectionCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "server_is_overloaded", "slow_down", "service_unavailable", "service_unavailable_error":
		return true
	default:
		return false
	}
}

// OnFailure runs after the pool has observed the bounded same-turn tail. Only
// this boundary can confirm rejection; the first error by itself is provisional.
func (a *nativeSmartWSAttempt) failure(first, tail []byte, uncertainTail bool) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.uncertainTail = a.uncertainTail || uncertainTail
	a.replayUnsafe = a.replayUnsafe || uncertainTail
	a.safeRejected = !a.replayUnsafe && nativeSmartWSExplicitRejection(gjson.ParseBytes(first)) &&
		(len(tail) == 0 || nativeSmartWSExplicitRejection(gjson.ParseBytes(tail)))
	if len(tail) > 0 && gjson.GetBytes(tail, "type").String() == "response.failed" {
		return tail
	}
	return first
}

type nativeSmartWSPrefixedBody struct {
	io.Reader
	io.Closer
}

// Hold at most eight control events/64 KiB before the main SSE formatter can
// commit them. A confirmed rejection then reaches its existing HTTP error path.
// Acceptance or work immediately releases the original stream, byte for byte.
func stageNativeSmartWSRejection(resp *http.Response, a *nativeSmartWSAttempt) (*http.Response, error) {
	source := resp.Body
	reader := bufio.NewReader(source)
	var prefix []byte
	resume := func() (*http.Response, error) {
		resp.Body = &nativeSmartWSPrefixedBody{Reader: io.MultiReader(bytes.NewReader(prefix), reader), Closer: source}
		return resp, nil
	}
	frameStart := 0
	for frames := 0; frames < 8; frames++ {
		for {
			line, err := reader.ReadSlice('\n')
			prefix = append(prefix, line...)
			if err != nil && err != bufio.ErrBufferFull {
				_ = source.Close()
				return nil, err
			}
			if len(prefix) >= 64<<10 {
				return resume()
			}
			if err == nil && bytes.Equal(line, []byte("\n")) {
				break
			}
		}
		frame := prefix[frameStart:]
		frameStart = len(prefix)
		a.mu.Lock()
		safe := a.safeRejected && !a.replayUnsafe && !a.uncertainTail
		stop := a.replayUnsafe || a.outcome.Completed
		a.mu.Unlock()
		if safe {
			// The pool emits one compact JSON data line per validated event.
			if dataStart := bytes.Index(frame, []byte("\ndata: ")); dataStart >= 0 {
				payload := bytes.TrimSpace(frame[dataStart+len("\ndata: "):])
				status := openAIStreamFailureStatus(payload, extractOpenAISSEErrorMessage(payload))
				if status >= 400 && status <= 599 {
					_ = source.Close()
					copy := *resp
					copy.StatusCode = status
					copy.Status = strconv.Itoa(status) + " " + http.StatusText(status)
					copy.Header = resp.Header.Clone()
					copy.Header.Set("Content-Type", "application/json")
					copy.Header.Del("Content-Length")
					copy.ContentLength = int64(len(payload))
					copy.Body = io.NopCloser(bytes.NewReader(payload))
					return &copy, nil
				}
			}
		}
		if stop {
			return resume()
		}
	}
	return resume()
}
