-- 「快乐首字」：下游收到的第一个 SSE 事件（gateway.status 前置通知）的
-- 写出时刻，相对本次请求开始计时。first_token_ms 保持上游真实首字口径不变，
-- 使用记录默认展示本列，真实首字列由管理端按需打开。
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS happy_first_token_ms INT;
