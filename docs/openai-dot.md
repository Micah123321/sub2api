# OpenAI Dot 通道

在「账号管理 → 编辑账号」开启「Dot 云端通道」。新建 OpenAI OAuth 账号时也可设置。开关保存在 `extra.openai_dot_enabled`，默认关闭，仅对普通 OpenAI OAuth 订阅账号生效；Spark 影子账号、PAT 和 Agent Identity 不适用。

开启后，Responses、Chat Completions 和 Anthropic Messages 文本请求通过 Codex Cloud 的 `aeon_child` 线程执行，复用账号 OAuth 凭据和代理。支持流式与非流式文本、客户端函数工具及其文本／图片结果。输入 token 计数使用本地估算。WebSocket、Compact、实时语音、图像生成等未接入 Dot 的能力会被能力选择或请求校验排除；旧设置保留，关闭 Dot 后恢复原行为。

## 额度显示

账号列表单独显示 Dot 用量、真实额度桶标识、使用百分比、重置时间、窗口时长及采集时间。普通读取缓存 60 秒，刷新按钮强制重新读取；查询失败和没有窗口均明确显示，不伪装为 0%。渠道额度监控同样读取 Dot 窗口。

额度来自 Cloud `ReadAccountRateLimits`。独立面板不代表额外赠送一套额度：上游仅报告标准 `codex` 桶时标为共享，其余情况标为归属未确认，不自行推算容量。Dot 调度不使用旧的普通 Codex 用量快照；账号禁用、实际限流、分组、模型权限和并发限制继续生效。

## 推理强度

Responses 优先读取 `reasoning.effort`，兼容顶层 `reasoning_effort`；未指定时使用 `medium`，`none`／`minimal` 按 Cloud 支持的 `low` 执行。Chat Completions 和 Messages 完成协议转换后使用同一规则。用量记录保存实际送往 Cloud 的有效强度；显式非法值返回 400。支持的档位仍以具体账号和模型的上游返回为准。

## 客户端工具权限

携带客户端工具的 Dot 请求会显式设置 Cloud 线程的 `sandbox=SANDBOX_MODE_DANGER_FULL_ACCESS` 和 `approvalPolicy.string=ASK_FOR_APPROVAL_STRING_NEVER`，避免隐式云端只读模式被误用为本地工具限制。动态工具仍由客户端执行，客户端自己的沙箱、审批和用户明确的只读要求继续生效；这些 Cloud 字段不会修改 DSH 的本地权限配置。没有客户端工具的请求保留 Cloud 默认设置。

上游工作区若不允许该配置，网关保留其 403 错误，不静默换权限重试。协议字段来源可参照 [Dot 桥接实现](https://github.com/DaBinBinah/chatgpt-dot-bridge/blob/main/lib/aeon-client.mjs)；真实账号的最终线程策略及模型行为仍需运行验证。

## 对话续接

Dot 响应 ID 为 `resp_dot_*`，工具调用 ID 为 `call_dot_*`。HTTP 续接先校验 API Key 所有权，再绑定原上游账号与 ChatGPT 工作区；失效或其他 Key 的句柄会返回明确错误，不迁移到另一个账号执行。并行工具结果需一批提交。调度候选列表是精简缓存，预筛选只核对账号、Dot 开关、可调度状态和分组；读取完整账号后才核对工作区身份，避免缓存缺少凭据字段造成误报 503。

续接状态仅保存在当前进程内，闲置有效期一小时，最多保留 4096 个会话。进程重启后应开始新会话；多实例部署需保持续接请求落到同一实例。已完成的闲置会话可为新请求腾出空间，待回传工具会话优先保留。

## 验证范围

协议与 HTTP 入口采用合成上游夹具验证；页面采用当前源码构建、模拟 API 和隔离浏览器验证。真实 Plus／Team／Pro 账号的 Cloud 权限、服务端模型开放范围及额度归属仍以实际账号返回为准。实现不会自动开关现有账号，也不自动部署或调用真实账号。

版本来源、构建步骤和上线验证范围见 [2026-12-09 发布记录](releases/20261209-dot.md)。
