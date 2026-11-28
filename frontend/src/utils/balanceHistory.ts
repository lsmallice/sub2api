// payment_type is resolved by the server against the user's actual order.
export function balanceRechargeTitle(item: { type: string; payment_type?: string }): string {
  switch (item.payment_type) {
    case 'alipay': return 'redeem.balanceAddedAlipay'
    case 'wxpay': return 'redeem.balanceAddedWechat'
    case 'crypto': return 'redeem.balanceAddedCrypto'
    default: return item.payment_type || item.type === 'payment_balance'
      ? 'redeem.balanceAddedPayment'
      : 'redeem.balanceAddedRedeem'
  }
}
