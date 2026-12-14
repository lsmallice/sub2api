export default {
  upstreamMonitor: {
    balanceNote: 'Latest valid balance per wallet. Unlinked keys are counted separately.',
    pendingShort: 'Pending',
    siteKind: {
      label: 'Site type',
      sub2api: 'Sub2API',
      newapi: 'New API',
      openai_compatible: 'OpenAI billing',
      official: 'Official',
      custom: 'Custom',
    },
    wallet: {
      badge: 'Wallet',
      keyUnlimited: 'Key unlimited',
      keyQuota: 'Key quota',
      accountWallet: 'Account balance',
      unauthorized: 'Wallet unauthorized',
      unlimited: 'Unlimited',
      unitAssumedShort: 'Default ratio',
      unitAssumedNote: 'Converted at New API default ratio (500,000 points = $1); if the upstream changed its ratio or display currency, amounts are approximate.',
    },
    status: {
      ok: 'OK',
      pending: 'Reading',
      stale: 'Stale',
      failed: 'Failed',
      unsupported: 'Unsupported',
      unknown: 'Not sampled',
    },
  },
}
