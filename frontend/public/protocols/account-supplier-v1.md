# 账号供应商统一接口 v1

协议标识：`supplier-v1`。主站提供规范和调用端，供应商负责部署以下 HTTP API。
主站配置供应商的 Base URL 与 Bearer 密钥，不选择号商、不配置字段映射。
不兼容此规范的第三方，可自行实现一个对外符合本规范的转换服务，并将其 URL 配入主站。

## 职责

| 组件 | 负责 |
| --- | --- |
| 供应商 API / 外部转换服务 | 报价、钱包金额、幂等下单、订单状态、交付凭据与真实租期 |
| 主站上游管理 | 接入地址、加密密钥、连接代理、渠道并发与预算配置 |
| 主站自动化补号 | 需求预测、预算预占、采购选择、持久订单、轮询与下载 |
| 主站账号自动化 | 交付后的幂等入库、代理/Ipv6 分配、准入验证、调度与健康 |

供应商交付不得改变主站分组、代理、Ipv6、WS、并发、调度开关或健康策略。
v1 每单交付一个 OpenAI OAuth 账号；扩展其他平台或多账号交付需要升级协议。

## 通用约定

- 所有路径相对 Base URL，例如 `https://supplier.example.com/api/v1`。
- 使用 HTTPS，不允许接口重定向。服务器仅在明确允许的本地测试环境接受 HTTP。
- 请求头：`Authorization: Bearer <密钥>`、`Accept: application/json`、`X-Account-Supplier-Protocol: 1`。
- JSON 成功响应不加 `data`、`job` 等包裹层。最大响应 2 MiB。
- 金额统一使用供应商积分，最多 8 位小数，范围 `0 <= 金额 < 1000000000000`。推荐十进制字符串，不做隐含的除 100 等换算。
- `price_version` 是正整数；套餐价格或条款变化必须增加版本。
- 订单 ID、套餐 ID、幂等键以字母或数字开头，只含 ASCII 字母、数字、下划线、短横线、点，总长不超过 160。
- 真实租期 `expires_at` 接受 Unix 秒整数、带时区的 RFC3339 字符串或 `null`。空值表示未知，不能用登录 token 到期时间替代。未知租期交付会进入人工核对，不会凭空补租期。
- 供应商不能将 `review`、超时或断线解释为新订单。状态和计费分别表达。

## 接口一：钱包与报价

`GET /catalog`

```json
{
  "available": "1000.00",
  "reserved": "12.50",
  "items": [
    {
      "service": "refill",
      "plan": "pro-monthly",
      "price": "12.50",
      "price_version": 7,
      "enabled": true,
      "terms": "真实租期以交付 expires_at 为准",
      "reason": ""
    }
  ]
}
```

`available` 是可用于新采购的余额，`reserved` 是供应商已预占的积分；均为必填。
`items` 为 1–500 个套餐。无货时保留套餐并设置 `enabled:false`，不要用接口错误代表缺货。
`service` 固定为 `refill`。`reason` 可选；`terms` 最长 16384 字节。
主站自行计算报价摘要 `digest`，供应商无需提供。

当前 beta 的本地预算按接口同源地址（协议、主机、端口）共享，不按独立客户钱包拆分。
同源的不同密钥共享上限；接入多个不同钱包或共享同源转换器时需考虑这一限制。

## 接口二：提交订单

`POST /refills`

请求头必须包含 `Content-Type: application/json` 和 `Idempotency-Key`。

```json
{
  "plan": "pro-monthly",
  "format": "sub2api",
  "price_version": 7
}
```

每次请求固定采购一个账号。返回 200 或 201，响应体为下面的完整订单对象。

供应商必须在购买或扣款前持久化幂等键和请求体。同一客户的相同幂等键与相同请求体必须返回同一个订单，包括响应丢失后的重试。
相同键配不同请求体应返回 409，不执行新购买；主站将保留原订单等待核对。
报价版本过期返回 409，不扣款。主站不会因为 409、5xx、超时自动创建替代付费请求。
幂等记录必须覆盖整个订单及售后生命周期，不能短期过期后再次扣款。

## 接口三：查询订单

`GET /refills/{id}`

提交和查询返回同一结构，以下字段都须提供（租期未知时用 `null`）：

```json
{
  "id": "order-001",
  "status": "succeeded",
  "service": "refill",
  "plan": "pro-monthly",
  "format": "sub2api",
  "quantity": 1,
  "price": "12.50",
  "price_version": 7,
  "result_ready": true,
  "entitlement_status": "confirmed",
  "billing_status": "consumed",
  "delivery_version": 1,
  "email": "account@example.test",
  "expires_at": "2030-01-01T00:00:00Z"
}
```

| 字段 | 值与含义 |
| --- | --- |
| `status` | `queued` 排队、`processing` 处理中、`review` 人工核对、`succeeded` 成功、`failed` 明确失败、`unavailable` 明确缺货 |
| `entitlement_status` | `pending` 待确认、`confirmed` 已确认、`rejected` 权益被拒绝 |
| `billing_status` | `reserved` 预占、`consumed` 已消费、`released` 已释放或退款 |
| `result_ready` | 是否存在可下载交付；不根据 `status` 猜测 |
| `delivery_version` | 无交付为 0；有交付须 >=1；每次凭据变更单调递增 |
| `email` | 无交付时可为空；有交付时须为稳定账号身份，与交付凭据一致 |

`queued`、`processing`、`review` 也可以 `result_ready:true`，表示已有交付但业务仍在处理。
`failed` 或 `unavailable` 不能同时标记交付就绪。
只有明确失败/缺货且 `billing_status:released`、尚未入库时，主站才允许按规则采购备用渠道。
未知状态、字段缺失或契约不匹配均保留原订单和预算，不推断为免费失败。
供应商应返回精确的原套餐、数量、价格、报价版本；主站会与下单快照核对。

## 接口四：下载交付

`GET /refills/{id}/delivery`

```json
{
  "order_id": "order-001",
  "delivery_version": 1,
  "type": "sub2api-data",
  "version": 1,
  "accounts": [
    {
      "platform": "openai",
      "type": "oauth",
      "expires_at": "2030-01-01T00:00:00Z",
      "credentials": {
        "email": "account@example.test",
        "access_token": "EXAMPLE-ONLY-NOT-A-REAL-TOKEN",
        "refresh_token": "EXAMPLE-ONLY-NOT-A-REAL-REFRESH-TOKEN",
        "expires_at": 1890000000
      }
    }
  ]
}
```

`order_id` 必须等于请求订单，`delivery_version` 必须等于最近查询版本。
发生下载/查询版本竞态时，主站会重新查询原单，不会导入不匹配版本。
`version:1` 是交付文件格式版本，不是凭据版本。
`accounts[0].expires_at` 是真实租期，`credentials.expires_at` 是 token 到期时间，两者不能混用。
账号邮箱与订单绑定后不能随凭据版本更换。凭据更新幂等作用于同一账号，不重置人工设置。

允许的凭据字段：`email`、`access_token`、`refresh_token`、`id_token`、`client_id`、`expires_at`、`plan_type`、`account_id`、`chatgpt_account_id`、`chatgpt_user_id`、`organization_id`、`token_type`。
除必填的邮箱和 access token 外，其余字段可选，值只能是字符串或数字。
账号外的代理、分组、extra 和站点调度参数不会被导入。

## 失败、轮询和适配层

- HTTP 401/403 表示认证失败；429 可带 `Retry-After`；5xx 表示暂时不可用。均不作为订单已取消或已退款的证据。
- 主站一次请求最多等待约 25 秒；常规轮询在上次响应后至少等 20 秒，并遵守更长的 `Retry-After`（上限 24 小时）。
- 状态查询 404 也不能触发重新购买。提交响应丢失时重复原请求和原幂等键；已知订单 ID 后只查询原单。
- 操作员解除阻塞只允许后续补号，原订单继续查询，已预占预算保留，两单都可能交付和收费。
- 外部转换器负责将第三方的路径、字段、单位、身份、状态转换成上述固定语义，并维护原始订单与统一订单 ID 的稳定映射。
- 若第三方没有可靠幂等下单能力，转换器需要持久化映射并实现提交串行化与不确定结果核对，不能直接重试付费下单。
- 主站没有按号商名称选择的特殊采购逻辑；旧 beta 原订单的冻结协议仅用于兼容查询，不用于新采购。

## 最低联调清单

1. 报价与钱包金额按统一单位返回，报价变更使旧版本下单返回 409。
2. 相同幂等键重发或丢失响应后重试，始终只有一笔购买与扣款。
3. 人工核对期间可查询；明确失败并释放预占后才能表示采购失败。
4. 未知租期保持未知；不能从 token 过期时间补真实租期。
5. 交付核对订单、邮箱及版本；凭据升级更新原账号，不重复导号。
6. HTTP 错误、截断 JSON、错误版本不会变成成功交付或退款。

所有示例都是虚构数据。联调使用模拟服务，不调用真实付费供应商。
