# Gemini 文本字段清洗与 Responses 429 排查

本功能作用于 Antigravity 最终上游模型为 Gemini 的明确文本字段。原生 Gemini、Messages、Chat Completions 和 OpenAI Responses 共享入口。范围包括系统文本、user/model 消息历史、工具描述、参数和返回值 JSON Schema 的 description，以及工具返回中的明确文本内容。沿用已配置的精确规则，不删除消息或进行全字段字符串替换。

工具名、参数名、调用 ID、函数调用参数值、带 thoughtSignature 或 thought=true 的完整推理片段、图片和文件内容、JSON Schema 的 enum/const/default/examples/required、未知业务对象均保持原值。Schema 只沿已知 Schema 子节点遍历描述字段；工具结果只识别 content/text/output 文本及明确的文本块，不递归改写任意业务 JSON。

## Stravia 原生系统指令传输模式

账号管理 → 编辑 Antigravity 账号 → GCP Project ID 下方的“Gemini 系统指令模式”可选择跟随服务设置、兼容模式、原生前缀、原生历史。账号配置保存于 `extra.gemini_system_prompt_mode`；显式 `legacy/native_prefix/native_history` 优先于服务环境变量，`inherit` 或缺省时继承 `GEMINI_SYSTEM_PROMPT_MODE`。账号设置保存后由后续请求读取，无需重启；已经在途的请求保持原模式。仅作用于最终上游模型为 Gemini 的 Antigravity 请求，包括账号模型映射与搜索降级。

服务环境变量 `GEMINI_SYSTEM_PROMPT_MODE` 仍作为继承默认值；修改环境变量需重建容器/重启进程。默认值、空值及未知环境值使用 `legacy`，保持既有行为。

| 值 | 行为 |
| --- | --- |
| `legacy` | 保留生产现有身份处理及文本字段精确清洗范围。 |
| `native_prefix` | 在系统文本首部加入 296 字节原生身份前缀，原指令仍在系统层，不执行正则清洗。 |
| `native_history` | 系统层使用原生前缀及指令桥接说明；原系统 parts 完整放入开头的适配器 user 消息，紧接一条 model 确认，再保留原会话。此模式不执行正则清洗。 |

针对 DSH 的对照配置：

```env
GEMINI_SYSTEM_PROMPT_MODE=native_history
GEMINI_SANITIZE_DIAGNOSTICS=1
```

新模式优先于 `GEMINI_SANITIZE_RULES_FILE`，该文件仍保留但不参与新模式处理。回退时设 `GEMINI_SYSTEM_PROMPT_MODE=legacy` 并重启，原清洗配置重新生效。诊断只输出 `gemini_system_prompt mode=native_history applied=true`，不记录系统提示词或消息正文；`applied=true` 仅指请求变换成功，非上游接受证明。

参考 StraviaPlatform 提交 [`aa69767523da8010cbbbd306bded13f212ec52e2`](https://github.com/Stravia-AI/StraviaPlatform/blob/aa69767523da8010cbbbd306bded13f212ec52e2/backend/crates/stravia-vendor-antigravity/src/wire.rs#L669-L770) 的原生前缀与合成历史机制（AGPL-3.0-only）。前缀对应其声明的 agy 1.5.11 首 296 字节。参考项目默认启用，仅搬移顶层 instructions；本项目为了兼容普通 DSH Responses，显式选择 `native_history` 时搬移协议转换后的全部 system parts，包括 input 中的 system/developer。这是有意的适配差异，不是完全相同的传输。

桥接说明明确原指令优先于原生身份，后续用户与工具输出仍为普通会话数据；消息角色变化可能影响模型对指令的遵循，属于需真实调用验收的行为变化。原始 system/developer 在既有 Responses 转换中已经合并，新模式保留合并后的文本和顺序，不恢复已经丢失的角色来源。工具 schema、参数、结果、用户消息及历史顺序不做额外文本替换；仅在历史前插入两条消息。原生 Gemini 多 part/签名与未知 JSON 字段保留；Messages 的新模式跳过旧身份、静默边界和 OpenCode 系统文本过滤，仍保留原有 MCP 协议注入。重复应用相同模式不叠加历史。

Stravia 的更新日志明确不保证避免 429；CLI 身份捕获也未证明 Google 接受推理。因此本次不盲目升级 User-Agent、TLS 指纹、重试次数，亦不采用其“裸 429 一律判为配额耗尽”的策略。已有同账号小请求成功、大请求 429 的证据不能证明配额耗尽。

测试使用大于 140 KiB 的合成指令和内存上游，覆盖 DSH 没有顶层 instructions 的请求，以及有 instructions、system/developer、工具往返、流/非流、原生/Messages、非 Gemini 隔离、空系统、无损 JSON 和重复应用。真实 429 改善仍需同账号同模型串行对照，保持工具和请求内容一致，仅改变本开关。新模式不减少原始提示词 token 数。

账号级配置更新修复了 native Gemini 通路中 Responses/Chat 前置身份规范化、转换器裁剪系统文本空白和后置身份注入的问题；legacy 与最终非 Gemini 通路继续原处理。未配置的账号默认继承服务 legacy，不批量修改已有账号。原生模式的真实上游对照验收尚未执行，不保证改善429或模型指令遵循。

## 默认关闭与显式预设

未设置 `GEMINI_SANITIZE_RULES_FILE` 时没有默认路径，也不读取规则文件。构造全局实例不访问环境变量或磁盘；首次请求才加载。省略模式或使用 `off` 时，清洗接口逐字节返回原文。既有协议转换和身份注入不受此开关控制。

环境变量指向 UTF-8 JSON。基础示例见 [gemini-sanitize-rules.example.json](../deploy/gemini-sanitize-rules.example.json)，Harness 示例见 [gemini-sanitize-harness.example.json](../deploy/gemini-sanitize-harness.example.json)，两者均默认关闭。

```json
{
  "mode": "audit",
  "presets": ["dsh-identity", "codex-identity"],
  "rules": []
}
```

| 模式 | 行为 |
| --- | --- |
| `off` | 不执行规则，默认值。配置仍需完整通过校验。 |
| `audit` | 计算规则命中与预期变化，返回原文；配合诊断开关查看结果。 |
| `merge` | 依次执行显式选择的预设和外部规则。没有隐式启用的内置规则。 |
| `replace` | 使用本配置完整定义的规则集，同样包含显式选择的预设及外部规则。与 merge 结果一致。 |

`presets` 和 `audit` 需要本次新版后端；旧版严格解析器不识别这些字段或模式，会忽略无效的新配置并保留旧快照。应先部署新版，再启用新配置。

旧配置不含 `presets` 时继续只使用原有外部规则。所有模式按 `presets` 数组顺序执行预设，再按 `rules` 顺序执行外部规则；后者可进一步处理前者输出。预设名重复或未知会使整份新配置失效。

| 预设 | 处理内容 | 证据与边界 |
| --- | --- | --- |
| `claude-code-identity` | Claude Code CLI、Desktop 与 Agent SDK 的已知完整身份行改为中性编码助手身份。 | 来源为 CLIProxyAPI #7904；未知尾部不丢弃、不匹配。 |
| `claude-code-harness` | 安全测试说明、终端 Markdown 说明、系统更新与粘贴内容的固定措辞。 | 对完整已知说明等义改写；只掌握前缀的说明仅替换前缀，保留后续权限与信任约束。没有整段通配删除。 |
| `dsh-identity` | `You are an AI agent powered by DeepSeek Harness.` 改为中性身份。 | 已核对本地 DSH 组件源码；该句是否导致当前账号 429 尚未通过真实调用验证。 |
| `codex-identity` | `You are Codex, a coding agent/an agent based on GPT-….` 身份句。 | 兼容项目内既有模板及相应句式；保留同一行后续任务约束。实际命中不证明它就是 429 原因。 |

预设没有宣称处于不存在的执行环境，也不删掉授权、系统优先级、工具结果或外部粘贴内容的信任边界。中性改写与 issue 作者直接删除整行的方案有差异，不能把作者的 200 结果当成这些预设的实测效果。

外部规则格式保持不变：`{"pattern":"正则","replacement":"替换文本"}`。使用 Go regexp；replacement 是字面文本，`$1` 和命名捕获不会展开。JSON 换行转义正常解析。需要特殊客户端模板时追加明确规则，不对全部消息做品牌词替换。

## DSH 的 OpenAI Responses 链路

静态核对 DSH 0.2.1-rc.2 的已安装组件：普通 `openai-responses` 把系统提示词放入 `input[]`，角色根据模型能力为 `system` 或 `developer`，内容是字符串；`openai-codex-responses` 是另一条适配路径，可使用顶层 `instructions`。

Sub2API 的处理顺序：

1. `instructions` 与 `input[].role=system/developer` 汇入 Anthropic system。
2. 转换成 Gemini `systemInstruction.parts[].text`。
3. 执行本清洗器，再进行既有身份注入、请求清理和 v1internal 包装。

普通 Responses 的系统文本一直经过共享入口。新版也覆盖以 user 消息发送的运行环境快照、历史 model 文本、工具描述和明确文本输出。只有规则精确匹配的片段才会改变；普通品牌词提及和带未知前缀的文本不会因为扩大字段范围就自动命中。自定义 persona 仍可能需要单独配置规则。

## 诊断与启用

在主 Sub2API 进程中配置（路径是容器内路径）：

```env
GEMINI_SANITIZE_RULES_FILE=/app/data/gemini-sanitize-rules.json
GEMINI_SANITIZE_DIAGNOSTICS=1
```

首次添加环境变量或挂载需要按部署方式重建服务；既有路径中的规则内容支持请求触发热加载。推荐挂载包含规则文件的目录，单文件 bind mount 配合原子替换可能仍指向旧 inode。

先用 `audit` 对一条失败请求确认是否命中，再用 `merge` 比较相同账号、模型、请求内容在低并发下的表现。audit 不改变请求，因此不会因启用该模式而修复 429。无需将 Responses 改成 Chat Completions。

诊断默认关闭。设 `GEMINI_SANITIZE_DIAGNOSTICS=1` 后，每次共享入口处理完成后仅记录一条汇总，不记录原文、业务属性名、工具内容、规则正则、账号凭据或规则路径：

```
 gemini_sanitize mode=merge config=loaded rules=2 matched=dsh-identity/1 would_change=true changed=true skipped= fields_checked=8 fields_would_change=3 fields_changed=3 applied=true
```

- `config=unset`：路径未设置；`loaded`：配置成功加载。
- `invalid_disabled`：首份配置加载失败，目前关闭；`invalid_retained`：新配置失败，继续使用上一份有效配置。
- `matched`：发生文本替换的预设规则序号或外部 `rule/N`，不含匹配原文。
- `would_change`：完整规则链执行后文本是否不同；`changed`：是否实际返回改写文本。audit 的 changed 始终为 false。
- `skipped=input_limit/replacement_limit`：达到资源限制，整个文本返回原文；前面出现的规则序号只表示尝试过程，不表示实际提交了修改。

`fields_checked`、`fields_would_change`、`fields_changed` 是文本字段计数；`applied=false` 表示后续处理失败，汇总中的文本改写尚未成功返回。没有任何可检查文本时没有日志；即使没有系统文本，只要有消息或工具文本也会生成汇总。有命中也不能证明 429 是提示词限制。官方客户端和最小请求也失败时，继续查配额、容量、账号状态及上游明确的重试时间。裸 429 仍按现有模型范围冷却；本功能不取消限流、不自动更换规则重发。

DSH 默认重试策略包含 RATE_LIMIT，最多额外 5 次；是否生效取决于重试插件及 provider 配置。诊断时应限制该 provider 的重试次数，避免客户端重试与网关切号叠加。本次未修改 DSH 配置。

## 热加载、关闭与资源边界

首次调用检查文件，之后每隔至少 5 秒由下一次调用检查；没有后台线程，不依赖文件修改时间。内容和路径变更都在下一次检查时生效。新配置校验全部通过后才原子发布，每次文本处理使用一个完整快照。

坏 JSON、未知字段/模式/预设、重复预设、坏正则、非普通文件、删除文件和读取失败均保留最近有效快照，首次失败维持关闭。使用合法 `{"mode":"off"}` 关闭；删除文件不会关闭已加载规则。运行进程移除路径也会在下一次检查时关闭。

文件最多 1 MiB，预设展开加外部规则共最多 128 条。单条 pattern/replacement 各最多 4096 字节。输入和每步输出最多 4 MiB，单条规则最多 32768 次匹配。超限整段返回最初输入，不留下部分改写。关闭模式不裁剪空白、不规范化 Unicode 或换行。

## 验证与适用限制

单元测试使用临时规则文件及可控时钟，覆盖旧配置、预设边界、保留约束、audit、顺序、未知预设回退、关闭恢复、资源上限与并发快照。

Responses 回归在独立子进程中以合成 OAuth、内存上游执行流式与非流式 ForwardAsResponses，覆盖 instructions、system/developer、工具 schema/调用/结果、用户运行环境快照、最终包装请求和非 Gemini 隔离；同时检查原生 Gemini 与 Messages 入口。测试不连接真实数据库、Redis 或上游账号。具体执行结果见本任务的 verification.json，合成测试通过不代表真实上游 429 已消失。

参考：[CLIProxyAPI #7904](https://github.com/router-for-me/CLIProxyAPI/issues/7904)、[维护者的配置建议](https://github.com/router-for-me/CLIProxyAPI/issues/7904#issuecomment-7091142679)。
