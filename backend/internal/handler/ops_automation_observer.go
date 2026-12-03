package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// This writer forwards bytes immediately. Only bounded frame metadata is kept;
// it never captures request prompts, response text or credentials in storage.
type automationObserverWriter struct {
	gin.ResponseWriter
	mu                 sync.Mutex
	frame              []byte
	terminal           bool
	failed             bool
	truncated          bool
	body               []byte
	bodyTruncated      bool
	contentTypeChecked bool
	isSSE              bool
	healthErrorClass   string
	healthErrorCode    string
	healthStatus       int
	healthFailed       bool
}

func (w *automationObserverWriter) isSSELocked() bool {
	if !w.contentTypeChecked {
		w.isSSE = strings.Contains(w.Header().Get("Content-Type"), "text/event-stream")
		w.contentTypeChecked = true
	}
	return w.isSSE
}

func (w *automationObserverWriter) observeWrittenLocked(p []byte) {
	if !w.isSSELocked() && !w.bodyTruncated {
		if len(w.body)+len(p) <= 64<<10 {
			w.body = append(w.body, p...)
		} else {
			w.bodyTruncated = true
			w.body = nil
		}
	}
	w.observe(p)
}

func (w *automationObserverWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		w.failed = true
	}
	if n > 0 {
		w.observeWrittenLocked(p[:n])
	}
	return n, err
}

func (w *automationObserverWriter) WriteString(s string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.ResponseWriter.WriteString(s)
	if err != nil {
		w.failed = true
	}
	if n > 0 {
		limit := n
		if limit > len(s) {
			limit = len(s)
		}
		// observeWrittenLocked copies any bytes it retains and never mutates p.
		w.observeWrittenLocked(unsafe.Slice(unsafe.StringData(s), limit))
	}
	return n, err
}

func (w *automationObserverWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ResponseWriter.Flush()
}
func (w *automationObserverWriter) observe(p []byte) {
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			if len(w.frame)+len(p) > 64<<10 {
				w.truncated = true
				w.frame = w.frame[:0]
			} else if !w.truncated {
				w.frame = append(w.frame, p...)
			}
			return
		}
		if !w.truncated {
			if len(w.frame) == 0 {
				if end <= 64<<10 {
					w.observeLine(p[:end])
				} else {
					w.failed = true
				}
			} else if len(w.frame)+end <= 64<<10 {
				w.frame = append(w.frame, p[:end]...)
				w.observeLine(w.frame)
			} else {
				w.failed = true
			}
		} else {
			w.failed = true
		}
		w.frame = w.frame[:0]
		w.truncated = false
		p = p[end+1:]
	}
}
func (w *automationObserverWriter) observeLine(line []byte) {
	line = bytes.TrimSpace(line)
	if bytes.HasPrefix(line, []byte("data:")) {
		line = bytes.TrimSpace(line[5:])
	} else {
		return
	}
	if bytes.Equal(line, []byte("[DONE]")) {
		return
	} // DONE alone cannot prove protocol completion.
	if !automationLineMayMatter(line) {
		return
	}
	var item struct {
		Type     string          `json:"type"`
		Error    json.RawMessage `json:"error"`
		Response struct {
			Status            string          `json:"status"`
			Error             json.RawMessage `json:"error"`
			IncompleteDetails json.RawMessage `json:"incomplete_details"`
		} `json:"response"`
		Choices []struct {
			Finish *string `json:"finish_reason"`
		} `json:"choices"`
		Candidates []struct {
			Finish string `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(line, &item) != nil {
		return
	}
	if len(item.Error) > 0 && string(item.Error) != "null" {
		w.failed = true
		w.healthErrorClass, w.healthErrorCode, w.healthStatus = automationHealthErrorMetadata(item.Error)
	}
	if len(item.Response.Error) > 0 && string(item.Response.Error) != "null" {
		w.healthFailed = true
		w.healthErrorClass, w.healthErrorCode, w.healthStatus = automationHealthErrorMetadata(item.Response.Error)
	}
	terminal := item.Type
	if strings.HasPrefix(terminal, "response.") && (item.Response.Status == "failed" || item.Response.Status == "incomplete" || item.Response.Status == "cancelled" || item.Response.Status == "canceled") {
		terminal = "response." + item.Response.Status
	}
	switch terminal {
	case "error", "response.failed":
		w.healthFailed = true
		if w.healthErrorClass == "" {
			w.healthErrorClass = "account_upstream"
		}
	case "response.incomplete", "response.cancelled", "response.canceled":
		w.healthFailed = true
		var details struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(item.Response.IncompleteDetails, &details)
		w.healthErrorCode = service.AccountHealthErrorCode(details.Reason)
		w.healthErrorClass = service.AccountHealthProtocolErrorClass(0, w.healthErrorCode, "", terminal)
	}
	// Preserve the existing ramp verdict; operations uses its separate failure
	// classification for cancellation and failures inside completed envelopes.
	switch item.Type {
	case "error", "response.failed", "response.incomplete":
		w.failed = true
	case "message_stop":
		w.terminal = true
	case "response.completed":
		if item.Response.Status == "completed" {
			w.terminal = true
		}
	}
	for _, v := range item.Choices {
		if v.Finish != nil && *v.Finish == "length" {
			w.healthFailed, w.healthErrorClass, w.healthErrorCode = true, "request_content", "max_output_tokens"
		}
		if v.Finish != nil && (*v.Finish == "stop" || *v.Finish == "length" || *v.Finish == "tool_calls" || *v.Finish == "function_call") {
			w.terminal = true
		}
	}
	for _, v := range item.Candidates {
		if v.Finish == "MAX_TOKENS" {
			w.healthFailed, w.healthErrorClass, w.healthErrorCode = true, "request_content", "max_tokens"
		}
		if v.Finish == "STOP" || v.Finish == "MAX_TOKENS" {
			w.terminal = true
		}
	}
}

func automationHealthErrorClass(raw json.RawMessage) string {
	class, _, _ := automationHealthErrorMetadata(raw)
	return class
}

func automationHealthErrorMetadata(raw json.RawMessage) (string, string, int) {
	var item struct {
		Code   json.RawMessage `json:"code"`
		Type   string          `json:"type"`
		Status json.RawMessage `json:"status"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return "unknown", "", 0
	}
	var rawCode, rawStatus string
	var status int
	_ = json.Unmarshal(item.Code, &rawCode)
	_ = json.Unmarshal(item.Status, &rawStatus)
	_ = json.Unmarshal(item.Status, &status)
	if status == 0 {
		_ = json.Unmarshal(item.Code, &status)
	}
	if rawCode == "" {
		rawCode = rawStatus
	}
	code := service.AccountHealthErrorCode(rawCode)
	if rawCode == "" {
		code = service.AccountHealthErrorCode(item.Type)
	}
	return service.AccountHealthProtocolErrorClass(status, rawCode, item.Type, ""), code, status
}

// Read only bounded structured error metadata. Messages and response content
// never leave the request-local parser or enter the operations outcome.
func automationBodyHealthMetadata(raw []byte) (class, code string, status int) {
	if len(raw) > 64<<10 {
		return "", "", 0
	}
	var item struct {
		Error    json.RawMessage `json:"error"`
		Status   string          `json:"status"`
		Response struct {
			Error  json.RawMessage `json:"error"`
			Status string          `json:"status"`
		} `json:"response"`
		Choices []struct {
			Finish string `json:"finish_reason"`
		} `json:"choices"`
		Candidates []struct {
			Finish string `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return "", "", 0
	}
	for _, state := range []string{item.Status, item.Response.Status} {
		if state == "incomplete" || state == "cancelled" || state == "canceled" {
			return service.AccountHealthProtocolErrorClass(0, "", "", "response."+state), "", 0
		}
	}
	if len(item.Error) > 0 && string(item.Error) != "null" {
		return automationHealthErrorMetadata(item.Error)
	}
	if len(item.Response.Error) > 0 && string(item.Response.Error) != "null" {
		return automationHealthErrorMetadata(item.Response.Error)
	}
	for _, v := range item.Choices {
		if v.Finish == "length" {
			return "request_content", "max_output_tokens", 0
		}
	}
	for _, v := range item.Candidates {
		if v.Finish == "MAX_TOKENS" {
			return "request_content", "max_tokens", 0
		}
	}
	return "", "", 0
}

// Every verdict observeLine can reach hinges on one of a few JSON string
// literals (the terminal event types and finish reasons) or on an "error" key,
// which encoding/json matches case-insensitively. A line holding none of them
// as a whole string, and no \u escape that could spell one, cannot change the
// verdict whatever its structure, which spares decoding the great majority of
// data lines (plain deltas) in full.
//
// automationLineMayMatter is that conservative necessary condition: false
// means observeLine would leave failed and terminal untouched. One pass over
// the line: only a quote or a backslash needs a closer look.
func automationLineMayMatter(line []byte) bool {
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			if automationVerdictLiteralAt(line[i+1:]) {
				return true
			}
		case '\\':
			// Only fall back to json.Unmarshal when a \uXXXX escape decodes to an
			// ASCII byte that can appear in one of the verdict literals (or the
			// case-insensitive "error" key). Common escapes such as Go's HTML-safe
			// \u003c (<), \u003e (>), \u0026 (&), control bytes, and non-ASCII
			// runes cannot spell any verdict literal.
			if i+5 < len(line) && line[i+1] == 'u' {
				if u, ok := parseAutomationHex4(line[i+2 : i+6]); ok {
					if u < 128 && automationVerdictEscapeChar[u] {
						return true
					}
					i += 5
				}
			}
		}
	}
	return false
}

// automationVerdictEscapeChar marks ASCII characters that appear in at least
// one verdict literal ("response.failed", "response.incomplete",
// "response.completed", "message_stop", "stop", "length", "tool_calls",
// "function_call", "STOP", "MAX_TOKENS") or case-folded "error".
var automationVerdictEscapeChar = [128]bool{
	'.': true, '_': true,
	'A': true, 'E': true, 'K': true, 'M': true, 'N': true,
	'O': true, 'P': true, 'R': true, 'S': true, 'T': true, 'X': true,
	'a': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true,
	'h': true, 'i': true, 'l': true, 'm': true, 'n': true, 'o': true,
	'p': true, 'r': true, 's': true, 't': true, 'u': true,
}

func parseAutomationHex4(b []byte) (uint32, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var v uint32
	for i := 0; i < 4; i++ {
		c := b[i]
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint32(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint32(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= uint32(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

// The closing quote is part of each literal: they must be whole strings.
var (
	automationResponseLiterals  = []string{`response.failed"`, `response.incomplete"`, `response.completed"`, `response.cancelled"`, `response.canceled"`}
	automationMessageLiterals   = []string{`message_stop"`}
	automationStopLiterals      = []string{`stop"`}
	automationLengthLiterals    = []string{`length"`}
	automationToolLiterals      = []string{`tool_calls"`}
	automationFunctionLiterals  = []string{`function_call"`}
	automationUpperStopLiterals = []string{`STOP"`}
	automationMaxLiterals       = []string{`MAX_TOKENS"`}
)

// automationVerdictLiteralAt reports whether s, which follows an opening
// quote, is one of the verdict literals up to and including its closing quote.
func automationVerdictLiteralAt(s []byte) bool {
	if len(s) == 0 {
		return false
	}
	var candidates []string
	switch s[0] {
	case 'e', 'E':
		// A key that encoding/json folds onto "error" (ASCII only: no other
		// rune folds to e, r or o) or the "error" event type.
		return len(s) >= 6 && s[1]|0x20 == 'r' && s[2]|0x20 == 'r' && s[3]|0x20 == 'o' && s[4]|0x20 == 'r' && s[5] == '"'
	case 'r':
		candidates = automationResponseLiterals
	case 'm':
		candidates = automationMessageLiterals
	case 's':
		candidates = automationStopLiterals
	case 'l':
		candidates = automationLengthLiterals
	case 't':
		candidates = automationToolLiterals
	case 'f':
		candidates = automationFunctionLiterals
	case 'S':
		candidates = automationUpperStopLiterals
	case 'M':
		candidates = automationMaxLiterals
	default:
		return false
	}
	for _, literal := range candidates {
		if len(s) >= len(literal) && string(s[:len(literal)]) == literal {
			// All non-"error" verdict literals (terminal event types and finish
			// reasons) are matched exclusively as JSON string values, never as
			// object keys. In valid JSON a string immediately followed by ':'
			// (after optional whitespace) is always an object key — e.g.
			// "tool_calls":[...] on every Chat Completions tool-call delta.
			if !automationFollowedByColon(s[len(literal):]) {
				return true
			}
		}
	}
	return false
}

func automationFollowedByColon(rest []byte) bool {
	for _, b := range rest {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

func OpsAutomationObserver(engine *service.OpsAutomationService) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if engine == nil || !engine.NeedsObservation() || c.Request.Method != http.MethodPost || (!strings.HasSuffix(path, "/responses") && !strings.HasSuffix(path, "/messages") && !strings.HasSuffix(path, "/chat/completions") && !strings.Contains(path, ":generateContent") && !strings.Contains(path, ":streamGenerateContent")) {
			c.Next()
			return
		}
		started := time.Now()
		writer := &automationObserverWriter{ResponseWriter: c.Writer}
		c.Writer = writer
		c.Next()
		id := c.GetInt64(opsAccountIDKey)
		if id <= 0 {
			return
		}
		failedAccounts := map[int64]bool{}
		if raw, found := c.Get(service.OpsUpstreamErrorsKey); found {
			if events, ok := raw.([]*service.OpsUpstreamErrorEvent); ok {
				for _, e := range events {
					if e != nil && e.AccountID > 0 {
						failedAccounts[e.AccountID] = true
					}
				}
			}
		}
		for failedID := range failedAccounts {
			engine.ObserveOutcome(service.AutomationOutcome{AccountID: failedID, StartedAt: started, Success: false})
		}
		writer.mu.Lock()
		success := c.Request.Context().Err() == nil && writer.Status() >= 200 && writer.Status() < 300 && len(c.Errors) == 0 && !writer.failed && !failedAccounts[id]
		streaming := c.GetBool(opsStreamKey) || writer.isSSELocked()
		if streaming && !writer.terminal {
			success = false
		}
		if !streaming && !automationNonstreamSuccess(writer.body) {
			success = false
		}
		if len(service.GetOpsStreamErrors(c)) > 0 {
			success = false
		}
		writer.mu.Unlock()
		if failedAccounts[id] {
			return
		}
		groupID := int64(0)
		if g, ok := c.Request.Context().Value(ctxkey.Group).(*service.Group); ok && g != nil {
			groupID = g.ID
		}
		engine.ObserveOutcome(service.AutomationOutcome{AccountID: id, GroupID: groupID, Model: c.GetString(opsModelKey), StartedAt: started, Success: success})
	}
}

func automationNonstreamSuccess(body []byte) bool {
	var v struct {
		Type    string            `json:"type"`
		Object  string            `json:"object"`
		Status  string            `json:"status"`
		Error   json.RawMessage   `json:"error"`
		Content []json.RawMessage `json:"content"`
		Output  []json.RawMessage `json:"output"`
		Choices []struct {
			Finish *string `json:"finish_reason"`
		} `json:"choices"`
		Candidates []struct {
			Finish string `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(body, &v) != nil || len(v.Error) > 0 && string(v.Error) != "null" {
		return false
	}
	if v.Object == "response" {
		return v.Status == "completed" && len(v.Output) > 0
	}
	if v.Type == "message" {
		return len(v.Content) > 0
	}
	for _, c := range v.Choices {
		if c.Finish != nil && (*c.Finish == "stop" || *c.Finish == "length" || *c.Finish == "tool_calls" || *c.Finish == "function_call") {
			return true
		}
	}
	for _, c := range v.Candidates {
		if c.Finish == "STOP" || c.Finish == "MAX_TOKENS" {
			return true
		}
	}
	return false
}

// AccountOperationsObserver is independent from ramp/notification switches.
// Requests with no beta policy enabled incur only the atomic fast gate.
func AccountOperationsObserver(engine *service.AccountOperationsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if engine == nil || !engine.ObservationEnabled() {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		protocol := ""
		switch {
		case strings.HasSuffix(path, "/responses"):
			protocol = "responses"
		case strings.HasSuffix(path, "/chat/completions"):
			protocol = "chat_completions"
		case strings.HasSuffix(path, "/messages"):
			protocol = "messages"
		case strings.Contains(path, ":generateContent"), strings.Contains(path, ":streamGenerateContent"):
			protocol = "gemini_generate_content"
		}
		if protocol != "" && c.Request.Method == http.MethodPost {
			c.Request = c.Request.WithContext(service.WithAccountOperationsProtocol(c.Request.Context(), protocol))
		}
		if c.Request.Method != http.MethodPost || protocol == "" {
			c.Next()
			return
		}
		observationContext, epoch := engine.BeginObservation(c.Request.Context())
		c.Request = c.Request.WithContext(observationContext)
		started := time.Now().UTC()
		requestID := uuid.NewString()
		writer := &automationObserverWriter{ResponseWriter: c.Writer}
		c.Writer = writer
		c.Next()
		if c.Request.Context().Err() != nil {
			return
		}
		groupID := int64(0)
		if g, ok := c.Request.Context().Value(ctxkey.Group).(*service.Group); ok && g != nil {
			groupID = g.ID
		}
		native, hasNative := service.ObservedNativeSmartWSOutcome(c)
		failed := map[int64]bool{}
		seen := map[string]bool{}
		if raw, found := c.Get(service.OpsUpstreamErrorsKey); found {
			if events, ok := raw.([]*service.OpsUpstreamErrorEvent); ok {
				for _, e := range events {
					if e == nil || e.AccountID <= 0 || e.AccountOperationsAttemptID != "" {
						continue
					}
					key := fmt.Sprintf("%d:%d:%s:%d", e.AccountID, e.AtUnixMs, e.UpstreamRequestID, e.UpstreamStatusCode)
					if seen[key] {
						continue
					}
					seen[key] = true
					failed[e.AccountID] = true
					metadataClass, code, _ := automationBodyHealthMetadata([]byte(e.UpstreamResponseBody))
					class := service.AccountHealthProtocolErrorClass(e.UpstreamStatusCode, code, "", "")
					if metadataClass != "" && metadataClass != "unknown" {
						class = metadataClass
					}
					if e.Scope == "local" || e.Scope == "request" {
						class = service.AccountHealthErrorClass(e.UpstreamStatusCode, false, e.Scope == "local", e.Scope == "request")
					}
					if e.Kind == "request_error" && class == "unknown" && e.Scope != "local" && e.Scope != "request" {
						class = "account_transport"
					}
					engine.ObserveOutcome(service.AccountOperationsOutcome{AttemptID: requestID + ":" + fmt.Sprint(len(seen)), AccountID: e.AccountID, GroupID: groupID, StartedAt: started, CompletedAt: time.Now().UTC(), Terminal: true, ErrorClass: class, ErrorCode: code, StatusCode: e.UpstreamStatusCode, Protocol: protocol, EvidenceEpoch: &epoch})
				}
			}
		}
		id := c.GetInt64(opsAccountIDKey)
		if id <= 0 || hasNative && native.AccountID == id {
			return
		}
		writer.mu.Lock()
		status := writer.Status()
		streaming := c.GetBool(opsStreamKey) || writer.isSSELocked()
		success := status >= 200 && status < 300 && !writer.failed && !writer.healthFailed && len(c.Errors) == 0 && (streaming && writer.terminal || !streaming && automationNonstreamSuccess(writer.body))
		protocolClass := writer.healthErrorClass
		code := writer.healthErrorCode
		upstreamStatus := writer.healthStatus
		if !streaming && status >= 200 && status < 300 {
			protocolClass, code, upstreamStatus = automationBodyHealthMetadata(writer.body)
			if protocolClass != "" {
				success = false
			}
		}
		writer.mu.Unlock()
		class := service.AccountHealthErrorClass(status, false, true, false) // un-attributed gateway failures are local
		if protocolClass != "" {
			class = protocolClass
		}
		for _, e := range service.GetOpsStreamErrors(c) {
			success = false
			if e.RequestScoped {
				class = "request_content"
				continue
			}
			if e.AccountID == id && !e.RequestScoped {
				upstream := e.UpstreamStatus
				if upstream == 0 {
					upstream = e.IntendedStatus
				}
				upstreamStatus = upstream
				if e.Code != "" {
					code = service.AccountHealthErrorCode(e.Code)
				}
				candidate := service.AccountHealthProtocolErrorClass(upstream, code, e.ErrType, "")
				if protocolClass != "request_content" && protocolClass != "canceled" {
					class = candidate
				}
			} else {
				class = "local_capacity"
			}
		}
		if !success && failed[id] {
			return
		}
		if upstreamStatus >= 400 && upstreamStatus <= 599 {
			status = upstreamStatus
		}
		engine.ObserveOutcome(service.AccountOperationsOutcome{AttemptID: requestID + ":terminal", AccountID: id, GroupID: groupID, StartedAt: started, CompletedAt: time.Now().UTC(), Terminal: true, Success: success, ErrorClass: class, ErrorCode: code, StatusCode: status, Protocol: protocol, Model: c.GetString(opsModelKey), EvidenceEpoch: &epoch})
	}
}
