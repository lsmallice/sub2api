package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	flaggedPromptMark           = "openai_flagged_prompt"
	flaggedPromptSessionPrefix  = "invalid-prompt:session:"
	flaggedPromptHistoryPrefix  = "invalid-prompt:history:"
	FlaggedPromptRejected       = "invalid_prompt"
	FlaggedPromptHashBlocked    = "invalid_prompt_hash_blocked"
	FlaggedPromptSessionBlocked = "invalid_prompt_session_blocked"
)

// Preserve this turn's redacted excerpt, never a previous request's content.
// The log-only mode is excluded by CountFlaggedByUserSince.
func (s *ContentModerationService) RecordFlaggedPrompt(ctx context.Context, input ContentModerationCheckInput, action, lastTurn string) {
	if s == nil || s.repo == nil {
		return
	}
	snapshot, err := s.loadRuntimeSnapshot(ctx)
	if err != nil || !snapshot.riskControlEnabled || !snapshot.config.includesGroup(input.GroupID) || !snapshot.config.includesModel(input.Model) {
		return
	}
	if lastTurn == "" {
		lastTurn = extractCyberPolicyLastUserTurn(input.Endpoint, input.Body)
	}
	input.Body = nil
	log := s.buildLog(input, snapshot.config, action, true, FlaggedPromptRejected, 0, nil, lastTurn, nil, nil, "")
	log.Mode = "risk_control_log_only"
	s.enqueueRecord(input, snapshot.config, log, "", false, false)
}

// invalid_prompt also covers correctable errors such as a missing JSON-mode
// instruction. Only an explicit provider policy rejection can create a block.
func flaggedPromptError(code, message string) bool {
	if !strings.EqualFold(strings.TrimSpace(code), "invalid_prompt") {
		return false
	}
	message = strings.TrimSpace(strings.ToLower(message))
	message = strings.TrimSpace(strings.TrimPrefix(message, "invalid prompt:"))
	return strings.HasPrefix(message, "your prompt was flagged as potentially violating our usage policies") ||
		strings.HasPrefix(message, "your prompt was flagged as potentially violating our usage policy") ||
		strings.HasPrefix(message, "your prompt was flagged by our safety system")
}

func markFlaggedPrompt(c *gin.Context, status int, payload []byte) {
	if c != nil && IsFlaggedPromptRejection(status, payload) {
		c.Set(flaggedPromptMark, true)
	}
}

// IsFlaggedPromptRejection accepts only upstream error envelopes, never output text.
func IsFlaggedPromptRejection(status int, payload []byte) bool {
	if (status != http.StatusBadRequest && status != http.StatusOK && status != 0) || !gjson.ValidBytes(payload) {
		return false
	}
	root := gjson.ParseBytes(payload)
	switch root.Get("type").String() {
	case "", "error", "response.failed":
	default:
		return false
	}
	obj := root.Get("response.error")
	if !obj.IsObject() {
		obj = root.Get("error")
	}
	if !obj.IsObject() && root.Get("type").String() == "error" {
		obj = root
	}
	if !flaggedPromptError(obj.Get("code").String(), obj.Get("message").String()) {
		return false
	}
	for _, path := range openAIStreamErrorStatusPaths {
		if n := root.Get(path).Int(); n >= 400 && n != http.StatusBadRequest {
			return false
		}
	}
	return true
}

// TakeFlaggedPrompt consumes the marker once, including across WS turns.
func TakeFlaggedPrompt(c *gin.Context) bool {
	if c == nil || !c.GetBool(flaggedPromptMark) {
		return false
	}
	c.Set(flaggedPromptMark, false)
	return true
}

// Explicit session IDs are scoped to one key. A prompt_cache_key can be a
// shared cache bucket, so it is not sufficient evidence of a conversation.
func flaggedPromptSessionKey(id int64, c *gin.Context, body []byte) string {
	session := ExtractClientSessionID(c)
	if session == "" {
		session = ExtractAnthropicSessionHeaderID(c)
	}
	if session == "" {
		conversation := openAIRequestPayloadField(c, body, "conversation")
		if conversation.IsObject() {
			conversation = conversation.Get("id")
		}
		if conversation.Type == gjson.String {
			session = sanitizeSessionID(conversation.Str)
		}
	}
	if session == "" {
		return ""
	}
	return flaggedPromptSessionPrefix + hashCyberSessionBlockKey(id, session)
}

func flaggedPromptScope(id int64) string {
	return "invalid-prompt:scope:" + strconv.FormatInt(id, 10)
}

// Bind the transcript to context the existing transcript digest does not
// cover. In particular "continue" on a different parent is a different input.
func flaggedPromptHistoryNamespace(c *gin.Context, body []byte) string {
	h := sha256.New()
	for _, field := range []string{"previous_response_id", "system", "tools", "prompt"} {
		if value := openAIRequestPayloadField(c, body, field); value.Exists() {
			h.Write([]byte(field))
			h.Write([]byte{0})
			scratch := getCanonScratch()
			streamCompatSeedJSONToWriter(value.Raw, scratch, h)
			putCanonScratch(scratch)
			h.Write([]byte{0})
		}
	}
	return flaggedPromptHistoryPrefix + hex.EncodeToString(h.Sum(nil)) + ":"
}

// FlaggedPromptBlockKeys reuses the existing SHA-256 transcript digest computed
// before the streaming handler releases its body. Never block a shared prefix
// that ends before the refused turn.
func FlaggedPromptBlockKeys(id int64, c *gin.Context, body []byte, transcript []string) []string {
	if id <= 0 {
		return nil
	}
	var keys []string
	if key := flaggedPromptSessionKey(id, c, body); key != "" {
		keys = append(keys, key)
	}
	if len(transcript) > 0 {
		keys = append(keys, flaggedPromptHistoryNamespace(c, body)+transcript[0])
	}
	return keys
}

func (s *OpenAIGatewayService) BlockFlaggedPrompt(ctx context.Context, id int64, keys []string) {
	if id <= 0 || len(keys) == 0 {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	// Publish the hint and both exact keys in the same Redis transaction.
	// The hint is never a denial by itself.
	s.MarkCyberSessionBlocked(writeCtx, "", append(keys, flaggedPromptScope(id)))
}

// A scope hit only enables the bounded transcript lookup. It never denies a
// request on its own, including for histories beyond the prefix lookup limit.
func (s *OpenAIGatewayService) FindFlaggedPromptBlock(ctx context.Context, id int64, c *gin.Context, body []byte) string {
	store := s.cyberSessionBlockStore()
	if store == nil || id <= 0 {
		return ""
	}
	if enabled, _ := s.CyberSessionBlockRuntime(ctx); !enabled {
		return ""
	}
	// Only charge Redis time to the timeout. Digesting large histories can
	// take longer than the lookup budget on its own.
	lookup := func(keys []string) string {
		lookupCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		matched, err := store.FindCyberSessionBlocked(lookupCtx, keys)
		if err != nil {
			return ""
		}
		return matched
	}
	// The legacy scope lookup caches misses per process. A retry can hit
	// another slot immediately, so read the shared hint and session together.
	scope := flaggedPromptScope(id)
	keys := make([]string, 0, 2)
	if session := flaggedPromptSessionKey(id, c, body); session != "" {
		keys = append(keys, session)
	}
	if matched := lookup(append(keys, scope)); matched != scope {
		return matched
	}
	transcript := CyberSessionTranscriptLookupKeys(id, body)
	if len(transcript) == 0 {
		return ""
	}
	keys = make([]string, 0, len(transcript))
	prefix := flaggedPromptHistoryNamespace(c, body)
	for i := len(transcript) - 1; i >= 0; i-- {
		keys = append(keys, prefix+transcript[i])
	}
	return lookup(keys)
}

func IsFlaggedPromptSessionBlock(key string) bool {
	return strings.HasPrefix(key, flaggedPromptSessionPrefix)
}
