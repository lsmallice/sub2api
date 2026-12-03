package service

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/gin-gonic/gin"
)

// 「快乐首字」：上游 200 + SSE 已经建立、但模型还在思考时，先向下游发一条
// gateway.status 事件。它不携带模型文本、账号配额或计费信息，只让下游的
// 首 token 计时从「上游已连通」开始。
//
// 兼容模式 .delta 只是把事件名与 payload 换成带顶层 delta 字段的形状，
// 方便按 delta 判定首 token 的下游识别。
const (
	openAIHappyFirstTokenEvent      = "event: gateway.status\ndata: {\"type\":\"gateway.status\",\"metadata\":{\"gateway_status\":\"upstream_connected\"}}\n\n"
	openAIHappyFirstTokenDeltaEvent = "event: gateway.status.delta\ndata: {\"type\":\"gateway.status.delta\",\"delta\":\"upstream_connected\",\"metadata\":{\"gateway_status\":\"upstream_connected\"}}\n\n"
)

// openAIHappyFirstTokenDeadlineKey 保存本请求的前置通知截止时间。上游换号
// 重试会再次进入流式路径，但延迟只在首次决定，重试不得重新掷骰子。
const openAIHappyFirstTokenDeadlineKey = "openai_happy_first_token_deadline"

// Shared, read-only frames. The prelude is written verbatim on every request,
// so re-copying the constant into a fresh []byte only produced one allocation
// per streaming request. A single package-level backing array is safe because
// nothing mutates it: gin's ResponseWriter copies the bytes into its own
// buffer.
var (
	openAIHappyFirstTokenFrameBytes      = []byte(openAIHappyFirstTokenEvent)
	openAIHappyFirstTokenDeltaFrameBytes = []byte(openAIHappyFirstTokenDeltaEvent)
)

// openAIHappyFirstTokenFrame returns a shared frame slice. Callers must not
// mutate the returned bytes.
func openAIHappyFirstTokenFrame(deltaMode bool) []byte {
	if deltaMode {
		return openAIHappyFirstTokenDeltaFrameBytes
	}
	return openAIHappyFirstTokenFrameBytes
}

// openAIHappyFirstTokenDeadline 返回本请求的前置通知发送时刻。min/max 为
// 毫秒；两者相同时不引入随机性。结果按请求缓存在 gin.Context 上。
func openAIHappyFirstTokenDeadline(c *gin.Context, now time.Time, minMS, maxMS int) time.Time {
	if c == nil {
		return time.Time{}
	}
	if value, ok := c.Get(openAIHappyFirstTokenDeadlineKey); ok {
		if at, valid := value.(time.Time); valid {
			return at
		}
	}
	if maxMS < minMS {
		maxMS = minMS
	}
	delay := time.Duration(minMS) * time.Millisecond
	if span := maxMS - minMS; span > 0 {
		delay += time.Duration(rand.IntN(span+1)) * time.Millisecond
	}
	at := now.Add(delay)
	c.Set(openAIHappyFirstTokenDeadlineKey, at)
	return at
}

// openAIHappyFirstTokenSettingsFor 读取按 API key 分组生效的前置通知配置。
// 设置缺失或读取失败时返回零值（关闭），绝不影响请求本身。
func (s *OpenAIGatewayService) openAIHappyFirstTokenSettingsFor(ctx context.Context, c *gin.Context) HappyFirstTokenSettings {
	if s == nil || s.settingService == nil {
		return HappyFirstTokenSettings{}
	}
	settings := s.settingService.happyFirstTokenSettings(ctx)
	return settings.ForGroup(getOpenAIGroupIDFromContext(c))
}
