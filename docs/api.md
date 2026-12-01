# 星课表 · Android 客户端 API 契约

- **Base URL**：生产 `https://<域名>/api/v1`；模拟器调试 `http://10.0.2.2:8080/api/v1`
- **编码**：`application/json; charset=utf-8`（SSE 除外）
- **时间**：RFC3339 UTC，如 `2026-10-31T07:43:19Z`
- **ID**：UUIDv7 字符串
- **无信封**：成功直接返回业务对象，失败 `{error:{...}}`
- **列表**：分页列表为 `{items, next_cursor, has_more, total_estimate?}`；`/ai/models` 不是分页列表，结构见第 6 节
- **幂等**：注册按 `install_id`，启动上报按 `session_id`，重试必须复用同一值
- **请求体上限**：普通 JSON 接口 1 MiB，`POST /ai/chat/completions` 上限 20 MiB，超出返回 `413 PAYLOAD_TOO_LARGE`（`/ai/chat/completions` 另加文本 `messages` + `tools` + `tool_choice` ≤131072 字节，图片最多 5 张、单张解码后 ≤4 MiB、单次合计 ≤12 MiB）

## 1. 请求头

| Header | 方向 | 必需 | 说明 |
| --- | --- | --- | --- |
| `Authorization: Bearer <token>` | 请求 | 除注册外必需 | 设备 access_token |
| `Content-Type: application/json; charset=utf-8` | 请求 | 有 body 时 | |
| `Accept` | 请求 | 否 | **服务端不校验**，是否流式只看 body 的 `stream` 字段 |
| `X-Client-Version` | 请求 | 建议 | versionName，如 `1.2.0`；服务端不校验，仅便于排查 |
| `X-Client-Version-Code` | 请求 | 建议 | versionCode，如 `120`；同上 |
| `X-Request-Id` | 请求 | 否 | 客户端 UUID；缺失时服务端生成 |
| `User-Agent` | 请求 | 建议 | `StarSchedule-Android/1.2.0 (Android 14; sdk 34; arm64-v8a)`；只进访问日志 |
| `X-Request-Id` | 响应 | 是 | 与请求一致或服务端生成，报错时展示给用户便于排查 |
| `X-Server-Time` | 响应 | 是 | 服务端 UTC 时间，用于时钟校正 |
| `X-Refresh-Token` | 响应 | 条件 | token 剩余 <7 天时出现，客户端静默替换本地 token |
| `X-RateLimit-Limit` | 响应 | 条件 | 挂了限流中间件的接口**每次请求**都返回，表示该接口的额度 |
| `X-RateLimit-Remaining` / `-Reset` | 响应 | 仅 429 | 剩余为 0；`Reset` 为 Unix 秒。正常 200 里没有这两个头 |
| `Retry-After` | 响应 | 仅 429 | 建议等待秒数 |

## 2. 统一错误体

```json
{
  "error": {
    "code": "RATE_LIMITED",
    "message": "请求过于频繁，请 12 秒后重试",
    "request_id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V",
    "details": { "retry_after": 12 }
  }
}
```

`code` 稳定不变供程序判断；`message` 可直接展示；`details` 可选。

## 3. POST /devices/register

注册并换取 token，**无需 Authorization**。

```json
{
  "install_id": "8f14e45f-ea4b-4c1e-9a3f-2b7c6d5e4f30",
  "android_id": "9774d56d682e549c",
  "platform": "android",
  "app_version": "1.2.0",
  "version_code": 120,
  "os_version": "14",
  "sdk_int": 34,
  "arch": "arm64-v8a",
  "locale": "zh-CN",
  "timezone": "Asia/Shanghai"
}
```

| 字段 | 类型 | 必需 | 约束 |
| --- | --- | --- | --- |
| `install_id` | string | 是 | 首启生成并存 DataStore，UUID，长度 8–64 |
| `android_id` | string | 是 | `Settings.Secure.ANDROID_ID`，8–64 位；服务端只存加盐哈希 |
| `platform` | string | 否 | 省略时按 `android` 处理；显式传非 `android` 会 `400` |
| `app_version` | string | 是 | ≤32 字符 |
| `version_code` | int | 是 | 1–2100000000 |
| `os_version` | string | 是 | 如 `14`，≤16 字符 |
| `sdk_int` | int | 是 | 21–99 |
| `arch` | string | 是 | ≤32 字符；服务端**不校验枚举**，传 `arm64-v8a` 等约定值即可 |
| `locale`、`timezone` | string | 否 | 仅用于统计与排查 |

响应 `200`：

```json
{
  "device_id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V",
  "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
  "token_type": "Bearer",
  "expires_in": 2592000,
  "expires_at": "2026-11-30T07:43:19Z",
  "is_new": true,
  "server_time": "2026-10-31T07:43:19Z"
}
```

- 同 `install_id` 重复注册 → 同一 `device_id`、新 token、`is_new=false`
- 限流：同 `install_id` 5 次/分，同 IP 60 次/时（后台可改）
- **静默重注册必须单飞**：多个请求同时 401 时只允许一个去注册，其余等待结果复用，否则会撞上 5 次/分的限制把自己限成 429
- 错误：`400 INVALID_ARGUMENT` / `403 DEVICE_BANNED` / `413 PAYLOAD_TOO_LARGE` / `429 RATE_LIMITED` / `500 INTERNAL`
- 正常注册体只有几百字节；收到 `413` 说明请求被构造错了（例如把整个日志塞进字段），按「上报数据异常」处理即可

## 4. GET /devices/me

```json
{
  "device_id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V",
  "status": "active",
  "platform": "android",
  "app_version": "1.2.0",
  "first_seen_at": "2026-10-01T02:11:00Z",
  "last_seen_at": "2026-10-31T07:40:12Z",
  "launch_count": 42,
  "suspect_reinstall": false,
  "ai": { "used_tokens": 1500, "daily_quota": 200000, "quota_unlimited": false, "reset_at": "2026-11-01T00:00:00+08:00" },
  "limits": { "rpm": 20, "inflight": 2 },
  "server_time": "2026-10-31T07:43:19Z"
}
```

`200` 继续；`401` 用同一 `install_id` 重新注册；`403` 停止上报与 AI 请求。

## 5. POST /launches

```json
{
  "session_id": "b1d2c3a4-5e6f-4a7b-8c9d-0e1f2a3b4c5d",
  "launched_at": "2026-10-31T07:39:58Z",
  "launch_type": "cold",
  "app_version": "1.2.0",
  "version_code": 120,
  "os_version": "14",
  "sdk_int": 34,
  "arch": "arm64-v8a",
  "extra": { "cold_start_ms": 820 }
}
```

| 字段 | 类型 | 必需 | 说明 |
| --- | --- | --- | --- |
| `session_id` | string | 是 | 每次启动一个 UUID，重试不变 |
| `launched_at` | string | 否 | 偏差 >±7 天或未来 >10 分钟时，服务端改用接收时间 |
| `launch_type` | string | 否 | `cold` / `warm`，默认 `cold` |
| 其余 | — | 否 | 缺失时取设备档案值 |
| `extra` | object | 否 | 预留扩展，≤1KB |

响应：`204 No Content`。重复上报同样 204。请求体超过 1 MiB 返回 `413 PAYLOAD_TOO_LARGE`（`extra` 建议 ≤1KB，正常不会触发）。

## 6. GET /ai/models

```json
{
  "items": [
    {
      "alias": "deepseek-chat",
      "display_name": "DeepSeek Chat",
      "provider_name": "deepseek",
      "context_window": 65536,
      "supports_stream": true,
      "supports_vision": true,
      "vision_mode": "supported",
      "is_default": true,
      "reasoning": { "mode": "effort", "efforts": ["minimal", "low", "medium", "high"], "default": "medium" }
    },
    {
      "alias": "deepseek-reasoner",
      "display_name": "DeepSeek Reasoner",
      "provider_name": "deepseek",
      "context_window": 65536,
      "supports_stream": true,
      "supports_vision": false,
      "vision_mode": "none",
      "is_default": false,
      "reasoning": { "mode": "fixed", "efforts": [], "default": "" }
    }
  ],
  "default": "deepseek-chat",
  "server_time": "2026-10-31T07:43:19Z"
}
```

- 返回**所有后台已开启**的模型，客户端可以任选其一（可同时开启多个）。
- 同一个模型只会有一家供应商处于启用状态，因此 `alias` 在可用列表里唯一，客户端直接用 `alias` 即可。
- `is_default` 标记默认模型，客户端不传 `model` 时使用它。
- **`default` 可能是空串**（后台默认模型在两次查询之间被关闭）：此时 `is_default` 全为 `false`，客户端应兜底取 `items[0]`。
- 没有可用模型时 `503 AI_NOT_CONFIGURED`（客户端隐藏 AI 入口）。
- `reasoning.mode`：`effort` 可设置强度、`fixed` 固定带思考（不能传）、`none` 不支持、`unknown` 尚未检测；`reasoning.default` 是**该模型实际会下发的默认档位**：后台只配一个全局值，服务端会把它收敛到本模型支持的档位（就近降档，等距取较低档），再原样返回；模型没有可用档位时为 `""`（表示不下发）。仅 `effort` 模型有意义。
- `vision_mode`：`supported` 支持图片理解（`supports_vision: true`）、`none` 不支持（向该模型传图会直接返回 `400 INVALID_ARGUMENT`）、`unknown` 尚未检测（允许尝试发图，由上游决定）。
- 缓存：响应带 `ETag` 与 `Cache-Control: private, max-age=60`；带 `If-None-Match` 命中时返回 `304`，此时**没有 body**，但 `X-Server-Time` 头仍是最新的。

## 7. GET /ai/config

```json
{
  "model": { "alias": "deepseek-chat", "display_name": "DeepSeek Chat", "context_window": 65536, "supports_stream": true, "supports_vision": true, "vision_mode": "supported", "reasoning": { "mode": "effort", "efforts": ["minimal", "low", "medium", "high"], "default": "medium" } },
  "limits": {
    "rpm": 20,
    "inflight": 2,
    "max_output_tokens": 4096,
    "max_input_bytes": 131072,
    "max_images": 5,
    "max_image_bytes": 4194304,
    "max_total_image_bytes": 12582912,
    "daily_token_quota": 200000,
    "quota_unlimited": false
  },
  "usage": {
    "used_tokens": 1500,
    "remaining_tokens": 198500,
    "request_count": 3,
    "reset_at": "2026-11-01T00:00:00+08:00"
  },
  "server_time": "2026-10-31T07:43:19Z"
}
```

`model` 是默认模型（客户端不传 `model` 时使用），`limits.max_input_bytes` 是 messages 总量上限。

`limits.quota_unlimited` 为 true 时不限制每日 Token，`usage.remaining_tokens` 为 null；为 false 时按正整数 `daily_token_quota` 限制，剩余额度为非负整数。Android 需根据布尔值显示“不限量”。详细迁移和后台设置语义见 [模型与额度变更](model-and-quota-changes.md)。

## 8. POST /ai/chat/completions

请求体（只接受下列字段，其余忽略）：

```json
{
  "messages": [
    { "role": "system", "content": "你是星课表助手" },
    { "role": "user", "content": "帮我查一下周三有什么课" }
  ],
  "tools": [
    {
      "type": "function",
      "function": {
        "name": "get_schedule",
        "description": "查询指定星期几的课程列表",
        "parameters": {
          "type": "object",
          "properties": {
            "weekday": { "type": "integer", "description": "星期几，1-7" }
          },
          "required": ["weekday"]
        }
      }
    }
  ],
  "tool_choice": "auto",
  "parallel_tool_calls": true,
  "reasoning_effort": "medium",
  "stream": true
}
```

带图片理解（仅支持内联 `data:image/*;base64,...`，禁止外链 URL）的请求示例：

```json
{
  "messages": [
    {
      "role": "user",
      "content": [
        { "type": "text", "text": "帮我识别这张课表图片里的周三课程" },
        {
          "type": "image_url",
          "image_url": {
            "url": "data:image/jpeg;base64,/9j/4AAQSkZJRg...",
            "detail": "high"
          }
        }
      ]
    }
  ],
  "stream": true
}
```

| 字段 | 类型 | 必需 | 约束 |
| --- | --- | --- | --- |
| `messages` | array | 是 | 1–100 条；`role ∈ {system,user,assistant,tool}`。`content` 支持字符串、`null`（仅 `assistant` 带 `tool_calls` 时）或多模态数组 `[{"type":"text","text":"..."},{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,...","detail":"auto"}}]`。仅 `user` 可传 `image_url`，仅支持 `jpeg/png/webp/gif` 的内联 `data:image/*;base64,...`（**禁止 `http/https` 外链 URL**）。单次最多 `5` 张图、单张解码后 ≤ `4 MiB`、全部图片解码后 ≤ `12 MiB`（超限返回 `413`）；文本 + `tools` + `tool_choice` 合计 ≤131072 字节 |
| `tools` | array | 否 | 最多 128 个；每项 `type` 必须为 `function`，`function.name` 唯一且 ≤128 字符，`function.parameters`（若提供）需为合法 JSON 对象，支持可选 `function.strict` |
| `tool_choice` | string \| object | 否 | `"none"` / `"auto"` / `"required"`，或 `{"type":"function","function":{"name":"..."}}`；未传 `tools` 时仅允许 `"none"`，指定函数名时必须存在于 `tools` 中 |
| `parallel_tool_calls` | bool | 否 | 是否允许单轮并行调用多个工具；未传 `tools` 时传该字段返回 `400 INVALID_ARGUMENT` |
| `top_p` | float | 否 | 0–1 |
| `stop` | string[] | 否 | ≤4 条 |
| `reasoning_effort` | string | 否 | `minimal` / `low` / `medium` / `high`；不传则用后台配置的全局默认档位（服务端会自动降到该模型最近的可选档，不会越界下发）。模型不支持思考强度、或**显式传入**的档位不在该模型支持列表时返回 `400 INVALID_ARGUMENT` |
| `stream` | bool | 否 | 默认 `false` |
| `model` | string | 否 | 取 `/ai/models` 里的 `alias`；省略则用默认模型。不存在或未启用返回 `400 MODEL_NOT_AVAILABLE` |

温度与 `max_tokens` 不再对外开放：输出上限由服务端 `max_output_tokens` 统一控制。

**非流式** `200 application/json`（普通回复与 `tool_calls` 回复）：

```json
{
  "id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V",
  "object": "chat.completion",
  "created": 1761896599,
  "model": "deepseek-chat",
  "choices": [
    { "index": 0, "message": { "role": "assistant", "content": "可以，已为你调整。" }, "finish_reason": "stop" }
  ],
  "usage": { "prompt_tokens": 12, "completion_tokens": 34, "total_tokens": 46, "estimated": false },
  "request_id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V"
}
```

模型触发工具调用时（`finish_reason: "tool_calls"`）：

```json
{
  "id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V",
  "object": "chat.completion",
  "created": 1761896599,
  "model": "deepseek-chat",
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": null,
        "tool_calls": [
          {
            "id": "call_001",
            "type": "function",
            "function": { "name": "get_schedule", "arguments": "{\"weekday\":3}" }
          }
        ]
      },
      "finish_reason": "tool_calls"
    }
  ],
  "usage": { "prompt_tokens": 48, "completion_tokens": 19, "total_tokens": 67, "estimated": false },
  "request_id": "01JB8Z3K4M5N6P7Q8R9S0T1U2V"
}
```

客户端在本地执行完工具后，将上一轮返回的 `assistant` 消息（原样保留 `tool_calls`、可选 `reasoning_content` 与 `extra_content`）以及对应的 `role: "tool"` 结果消息追加到 `messages` 中发起下一轮请求：

```json
{
  "messages": [
    { "role": "user", "content": "帮我查一下周三有什么课" },
    {
      "role": "assistant",
      "content": null,
      "tool_calls": [
        { "id": "call_001", "type": "function", "function": { "name": "get_schedule", "arguments": "{\"weekday\":3}" } }
      ]
    },
    { "role": "tool", "tool_call_id": "call_001", "content": "{\"courses\":[\"高等数学\"]}" }
  ],
  "tools": [ ... ]
}
```

**流式**响应头：

```
HTTP/1.1 200 OK
Content-Type: text/event-stream; charset=utf-8
Cache-Control: no-cache, no-transform
Connection: keep-alive
X-Accel-Buffering: no
X-Request-Id: 01JB8Z3K4M5N6P7Q8R9S0T1U2V
```

帧序列（每帧以空行结束）：

```
event: meta
data: {"id":"01JB8Z...","model":"deepseek-chat","alias":"deepseek-chat","request_id":"01JB8Z..."}

data: {"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}

data: {"choices":[{"index":0,"delta":{"content":"可以，"}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":34,"total_tokens":46,"estimated":false}}

data: [DONE]
```

流式工具调用帧示例（按 `delta.tool_calls[].index` 聚合 `id`、`function.name` 与增量拼接 `function.arguments`）：

```
event: meta
data: {"id":"01JB8Z...","model":"deepseek-chat","alias":"deepseek-chat","request_id":"01JB8Z..."}

data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_001","type":"function","function":{"name":"get_schedule","arguments":""}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"weekday\":3}"}}]}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":48,"completion_tokens":19,"total_tokens":67,"estimated":false}}

data: [DONE]
```

- 每 15 秒发注释帧 `: ping`，客户端忽略，不得当作结束
- 流内错误发 `event: error` 后关闭，**不再发 `[DONE]`**：

```
event: error
data: {"error":{"code":"UPSTREAM_TIMEOUT","message":"模型响应超时，请重试","request_id":"01JB8Z..."}}
```

- 客户端以 `[DONE]` 与 `event: error` 作为终止条件，文本按 `delta.content` 增量拼接，工具调用按 `delta.tool_calls[].index` 增量聚合
- **没有 `[DONE]` 的 EOF 视为异常终止**：上游连接中断时服务端直接断开，不发 `event: error`；90 秒无数据或达到供应商配置的整体超时时间时发送 `UPSTREAM_TIMEOUT`。整体超时覆盖连接、响应头与响应体，流式和非流式请求都生效。客户端必须把「连接关闭但未收到 `[DONE]`」标记为失败，否则 UI 会停在半句话
- **不自动重连**：重连会重复计费，由用户手动重发；服务端 90 秒无上游数据会发 `event: error` 后关闭

错误（写 200 之前）：`400 INVALID_ARGUMENT` / `400 MODEL_NOT_AVAILABLE` / `401` / `403 DEVICE_BANNED` / `413 PAYLOAD_TOO_LARGE` / `429 RATE_LIMITED` / `429 AI_QUOTA_EXCEEDED` / `502 UPSTREAM_ERROR` / `503 QUOTA_SERVICE_UNAVAILABLE` / `504 UPSTREAM_TIMEOUT`

- `413` 有两种来源：整个请求体超过 1 MiB，或 `messages` 合计超过 131072 字节
- 三类 `429` 都带 `Retry-After`（秒）和 `details.retry_after`：本机 QPS 超限、并发闸门（固定 1 秒）、上游 429（透传上游值，没有则 3 秒）
- 注意 `/ai/chat/completions` 的限流在 handler 内实现，**只有 `Retry-After`，不返回 `X-RateLimit-*`**（后者只出现在挂限流中间件的接口上）
- 额度耗尽时额外带 `X-Quota-Remaining: 0`

## 9. GET /ai/usage

```json
{
  "date": "2026-10-31",
  "daily_quota": 200000,
  "quota_unlimited": false,
  "used_tokens": 1500,
  "remaining_tokens": 198500,
  "request_count": 3,
  "reset_at": "2026-11-01T00:00:00+08:00"
}
```

## 10. 错误码与客户端动作

| HTTP | code | 场景 | 客户端动作 |
| --- | --- | --- | --- |
| 400 | `INVALID_ARGUMENT` | 参数缺失/越界 | 修正后重试，不自动重试 |
| 400 | `MODEL_NOT_AVAILABLE` | 传了未启用的 model | 重新拉 `/ai/config` |
| 401 | `UNAUTHENTICATED` | 缺 token / 格式错 | 用 `install_id` 重新注册 |
| 401 | `TOKEN_EXPIRED` / `TOKEN_INVALID` | 过期或验签失败 | 静默重注册后重放一次；**仅限尚未开始流式**，SSE 已收到帧后重放会二次计费 |
| 403 | `DEVICE_BANNED` | 设备被封禁 | 停止上报与 AI，不重试 |
| 404 | `NOT_FOUND` | 路径错误 | 客户端 bug |
| 413 | `PAYLOAD_TOO_LARGE` | 请求体 >1 MiB，或 messages 合计 >131072 字节 | 截断历史后重试，不要原样重发 |
| 429 | `RATE_LIMITED` | 频率超限（含上游 429、并发超限） | 读 `Retry-After` 退避；缺失时默认 3 秒 |
| 429 | `AI_QUOTA_EXCEEDED` | 当日额度耗尽（响应头 `X-Quota-Remaining: 0`） | 展示额度与 `reset_at`，当日不再请求 |
| 500 | `INTERNAL` | 服务端异常 | 指数退避重试 2 次 |
| 502 | `UPSTREAM_ERROR` | 上游报错/密钥失效 | 提示「服务暂时不可用」 |
| 503 | `AI_NOT_CONFIGURED` | 后台未配置模型 | 隐藏 AI 入口 |
| 503 | `QUOTA_SERVICE_UNAVAILABLE` | 配额存储不可用 | 提示稍后再试 |
| 504 | `UPSTREAM_TIMEOUT` | 上游超时 | 允许用户手动重发 |

### 重试矩阵

| 接口 | 幂等 | 自动重试 |
| --- | --- | --- |
| `/devices/register` | 是（install_id） | 网络错误重试 3 次，退避 1s/3s/7s |
| `/devices/me` | 是 | 2 次 |
| `/launches` | 是（session_id） | 最多 5 次；进程被杀后下次启动补投 |
| `/ai/models`、`/ai/config`、`/ai/usage` | 是 | 2 次 |
| `/ai/chat/completions` | 否 | 不自动重试；SSE 未收到 `[DONE]` 就断开视为失败，由用户手动重发 |

### 额度结算

请求前会按「输入估算 + 最大输出」预扣额度，结束时按上游返回的实际用量差额结算：

- 上游连接或非流式响应解析失败时整笔退还预扣额度；SSE 中断时仍结算已接收的内容，没有上游 usage 时估算已接收的输出，再退还预扣差额。跨零点结束的请求，其日用量和额度归入开始调用时的日期。
- 因此**客户端不要本地累加用量**，需要展示时重新拉 `/ai/usage`

按接口的限流（都按设备维度，超限返回 `429 RATE_LIMITED` 且带 `Retry-After`）：

| 接口 | 限制 |
| --- | --- |
| `POST /devices/register` | 同 `install_id` 5 次/分；同 IP 60 次/时 |
| `GET /devices/me`、`/ai/models`、`/ai/config`、`/ai/usage` | 120 次/分 |
| `POST /launches` | 120 次/分 |
| `POST /ai/chat/completions` | 20 次/分 + 并发 2（都可在后台「设置」里改） |

## 11. Android 实现要点

- OkHttp：普通请求 `callTimeout=15s`、`connectTimeout=10s`；SSE `callTimeout=0`、`readTimeout=0`，连续 45 秒无任何帧则主动断开
- SSE 用 `EventSource` 或手写 `BufferedSource.readUtf8Line()`：累积 `event:` 与多行 `data:`，遇空行派发
- token 存 EncryptedSharedPreferences；收到 `X-Refresh-Token` 立即覆盖写入
- 每次请求带 `X-Request-Id`（UUID，重试复用），异常提示带上它
- 401 重注册用单飞（Mutex + 共享结果），否则并发请求会把自己限流
- SSE 结束时校验最后一帧是 `[DONE]`；只收到 EOF 视为异常，UI 提示可重发
- 启动上报在 `Application.onCreate` 与 `ProcessLifecycleOwner.onStart` 各触发一次，各自生成新的 `session_id`
- 客户端不得内置任何上游 API Key，全部经 `/ai/chat/completions`
