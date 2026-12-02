import { useI18n } from 'vue-i18n'

const states: Record<string, [string, string]> = {
  healthy: ['健康', 'Healthy'], unhealthy: ['不健康', 'Unhealthy'], paused: ['已暂停', 'Paused'], unknown: ['未知', 'Unknown'], stale: ['数据过期', 'Stale'],
  active: ['生效中', 'Active'], unavailable: ['不可用', 'Unavailable'], idle: ['未触发', 'Idle'],
  pending: ['待处理', 'Pending'], queued: ['排队中', 'Queued'], processing: ['处理中', 'Processing'], review: ['待核对', 'Review'],
  succeeded: ['供应商已完成', 'Supplier completed'], failed: ['已确认失败', 'Confirmed failure'], uncertain: ['结果未确定', 'Uncertain'],
  admitted: ['已入库', 'Admitted'], updated: ['凭据已更新', 'Credentials updated'], duplicate: ['已幂等处理', 'Already processed'], manual_review: ['人工待核对', 'Manual review'],
  reserved: ['预算预占', 'Reserved'], spent: ['已结算', 'Spent'], released: ['已释放', 'Released'],
  downloaded: ['已下载', 'Downloaded'], ready: ['可下载', 'Ready'], waiting: ['等待中', 'Waiting'], none: ['暂无', 'None'],
  paid: ['已支付', 'Paid'], unpaid: ['未支付', 'Unpaid'], settled: ['已结算', 'Settled'], refunded: ['已退款', 'Refunded'],
  fulfilled: ['已兑现', 'Fulfilled'], expired: ['已到期', 'Expired'], cancelled: ['已取消', 'Cancelled'], blocked: ['等待解除阻塞', 'Blocked'],
  health_pause: ['健康规则暂停', 'Health rule pause'], recovery: ['健康恢复', 'Health recovery'], fallback_active: ['请求兜底启用', 'Request fallback activated'],
  fallback_idle: ['请求兜底撤销', 'Request fallback withdrawn'], fallback_unavailable: ['请求兜底不可用', 'Request fallback unavailable'],
  prepared: ['已预留，等待提交', 'Reserved, awaiting submission'], retry: ['等待重试', 'Retry pending'], charged: ['已扣费', 'Charged'], held: ['资金冻结', 'Funds held'],
  pending_admission: ['等待准入验证', 'Awaiting admission verification'],
  admission_egress_pending: ['等待分配交付出口', 'Awaiting delivery egress allocation'], admission_egress_unavailable: ['交付出口暂不可用', 'Delivery egress unavailable'],
  awaiting_verified_admission: ['等待账号准入验证', 'Awaiting verified account admission'], operations_admission_pending: ['等待账号运营完成准入', 'Awaiting operations admission'],
  configuration_changed: ['运营配置已更新', 'Operations configuration updated'], policy_revision: ['策略版本更新', 'Policy revision updated'],
  account_auth: ['上游认证失败', 'Upstream authentication failed'], account_rate_limit: ['上游限流', 'Upstream rate limit'],
  account_upstream: ['上游服务错误', 'Upstream server error'], account_transport: ['上游连接错误', 'Upstream connection error'],
  quote_or_order_conflict: ['报价或订单冲突，等待核对原单', 'Quote or order conflict; verify the original order'],
  health_paused: ['健康规则暂停', 'Health rule pause'], health_recovered: ['健康恢复', 'Health recovered'],
  request_fallback_enabled: ['请求兜底已启用', 'Request fallback enabled'], request_fallback_disabled: ['请求兜底已撤销', 'Request fallback withdrawn'],
  request_fallback_unavailable: ['请求兜底不可用', 'Request fallback unavailable'], request_fallback_unknown: ['请求兜底状态未知', 'Request fallback unknown'],
  healthy_oauth_available: ['已有健康 OAuth 账号', 'Healthy OAuth available'], oauth_evidence_missing: ['缺少健康证据', 'Missing health evidence'],
  awaiting_verified_recovery: ['等待核验恢复', 'Awaiting verified recovery'], fallback_account_ineligible: ['兜底账号不符合准入条件', 'Fallback account ineligible'], no_healthy_oauth: ['没有可用健康 OAuth', 'No healthy OAuth available'],
}

export function useAccountOperationsUi() {
  const { locale } = useI18n()
  const text = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
  const status = (value?: string | null) => value && states[value] ? text(...states[value]) : value ? `${text('待核对', 'Review')}: ${value}` : text('未提供', 'Not reported')
  const time = (value?: string | null) => {
    if (!value || !Number.isFinite(Date.parse(value))) return text('未知', 'Unknown')
    return new Date(value).toLocaleString(locale.value)
  }
  return { text, status, time }
}
