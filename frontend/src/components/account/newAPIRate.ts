import type { NewAPIRateBinding } from '@/types'

export function rateSourceLabel(source?: string, zh = true): string {
  switch (source) {
    case 'newapi_channel': return zh ? '渠道报价' : 'Channel rate'
    case 'newapi_bound': return zh ? '绑定参考价' : 'Linked reference'
    case 'newapi_public': return zh ? '公开参考价' : 'Public reference'
    default: return ''
  }
}

export function rateErrorLabel(reason?: string, zh = true): string {
  switch (reason) {
    case 'channel_required': return zh ? '待关联渠道或公开分组' : 'Choose a channel or public group'
    case 'channel_ambiguous': return zh ? '待选择渠道' : 'Choose a channel'
    case 'token_required': return zh ? '待绑定上游 Key' : 'Link an upstream key'
    case 'token_mismatch': return zh ? '绑定的 Key 不匹配' : 'Key mismatch'
    case 'pricing_unavailable': return zh ? '公开报价不可用' : 'Public pricing unavailable'
    case 'channel_unavailable': return zh ? '渠道查询失败' : 'Channel lookup failed'
    case 'group_rate_missing': return zh ? '分组未提供倍率' : 'Group rate unavailable'
    case 'invalid_binding': return zh ? '绑定配置无效' : 'Invalid binding'
    default: return ''
  }
}

export function validNewAPIRateBinding(binding: NewAPIRateBinding) {
  if (binding.source === 'channel') return Number.isSafeInteger(binding.channel_id) && (binding.channel_id ?? 0) > 0 && Number.isSafeInteger(binding.token_id) && (binding.token_id ?? 0) > 0
  if (binding.source === 'public') {
    const group = binding.group?.trim() ?? ''
    return !!group && group.toLowerCase() !== 'auto' && Array.from(group).length <= 128 && !/\p{Cc}/u.test(group)
  }
  return binding.source === 'auto'
}
