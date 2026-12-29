<h1 align="center">Capy2API Panel</h1>

<p align="center">
  <b>把 Capy 桌面客户端的广告支持免费模型变成 OpenAI / Anthropic 兼容 API 的多账号网关 · 附重写后的 Web 控制台</b><br>
  Go 单二进制 · 无外部依赖 · 前端不需要构建 · OpenAI Chat / Anthropic Messages / OpenAI Responses
</p>

<p align="center">
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26.10-00ADD8?logo=go&logoColor=white&style=flat-square">
  <img alt="API" src="https://img.shields.io/badge/API-OpenAI%20%7C%20Anthropic-412991?style=flat-square">
  <img alt="Deploy" src="https://img.shields.io/badge/Deploy-Single_Binary%20%7C%20Docker-2496ED?style=flat-square">
  <img alt="License" src="https://img.shields.io/badge/License-MIT-green?style=flat-square">
</p>

---

> **本仓库是 [zuiyi233/capy2api](https://github.com/zuiyi233/capy2api) 的分支（基线 `323bf36`，2026-12-27）。**
> 转发核心、协议兼容层、账号池、设备隧道、附件与工具桥接全部来自上游；
> 本分支只做一件事：把 `/panel/` 控制台按
> [workbuddy2api-panel](https://github.com/misakano7545/workbuddy2api-panel) 的结构与交互重写，
> 并补齐 Dockerfile / compose / 发版工作流。上游的协议细节见
> [`docs/PROTOCOL.md`](docs/PROTOCOL.md) 与 [`docs/DEPLOY.md`](docs/DEPLOY.md)。

> ⚠️ 本项目通过逆向 Capy 桌面端私有协议实现，**仅限本人授权账号、本机 / 私有环境使用**。
> 非官方客户端带来的账号风控 / 封禁由使用者自行承担；请勿用于对外转卖或批量小号。

## 面板做了什么

界面骨架与交互对齐 WorkBuddy2api Panel：左侧分组导航 + 顶部磨砂栏 + 视图分页 + `table.acc` 表格 +
`veil/dlg` 弹窗 + 右下角 toast，明暗两套主题（跟随系统 / 浅色 / 深色三态，首屏不闪）。
所有视图**先看再操作**：列表和状态先展示，耗时动作（登录、绑定设备、测试、用量拉取）只有点了才跑。

| 视图 | 内容 |
|---|---|
| 账号池 | 7 格状态条（总数 / 可用 / 禁用 / 请求中 / 设备在线 / 免费模型 / 排队）+ 账号表：账号与 UID、设备绑定与在线状态、启用/停用/认证失效标签、请求数、P50·P95、成功率；行内 测试 / 绑定设备 / 启用·停用 / 删除。弹窗加号分四页签：密码登录、验证码登录、粘贴凭证、本机 profile 导入 |
| 用量 | 每账号费用、Token、余额（每个账号两次上游请求，手动刷新，不自动轮询） |
| 模型与路由 | 自动发现的免费模型表（档位 / 提供方）+ 模型策略：`ads_only`、`allow_unknown`、手动放行 / 隐藏，可写时一次保存 |
| 客户端接入 | Base URL、密钥说明，三份可直接复制的 curl / Claude Code 片段 |
| 代理池 | 代理批量添加（URI / 订阅 / Clash 配置）、WARP 一键注册、自动测活与启停、按出口画像分区（国家+省），每代理绑号上限、固定地区绑定、账号行内出口下拉；支持 http / https / socks5 与进程内 WARP 隧道 |
| 运行指标 | 请求计数状态条（完成 / 进行中 / 失败 / 成功率 / 平均耗时 / P95 / 首字 P95）+ 最近请求表（结果、路径、模型、账号、缓存命中、大小、来源）+ 归档查询（结果 / 模型 / 账号 / IP 过滤） |
| 运行日志 | 按对话 / 隧道 / 系统分通道过滤的内存日志，缓冲溢出会提示丢了多少行 |
| 配置 | 具名 API Keys 表格（脱敏）+ 增改删弹窗（名称 / 密钥 / RPM / 并发 / 模型白名单 / 禁用）；运行配置只读摘要 |

### 代理池（region 敏感操作的出口控制）

Capy 的 `-ads` 免费模型会按出口 IP 做地域判定。出口走哪条由每个账号的绑定决定，优先级：

1. 账号绑定 `fixed`（指定节点）/ `region`（固定地区，地区内自动换节点）；
2. 账号绑定 `direct`（直连）；
3. 以上都没有 → 从「启用且健康」的节点里随机挑一条；没有可用节点则直连。

绑定在「账号池」每行的出口下拉里改，或在「代理池」页看。**出口对账号的全部出站生效**：业务 API（`api.capy.ai`）、公开 SSE、realtime WebSocket、设备隧道、Clerk 换票、用量/模型刷新。加号（密码/验证码登录）时先选出口，登录成功后落成该账号的绑定。

登录/加号这一步还没有 uid：弹窗里「本次登录出口」决定这次用哪条，登录成功后写成 `fixed` 或 `region` 绑定（失败只记日志，不阻断登录）。

代理池状态存在 `<data_dir>/proxy-pool.json`（与 `config.json` 分开，写入走原子替换 + `.bak`）。测活默认 URL `https://capy.ai/`，每 60 秒一轮、30 秒超时，连续失败 3 次自动禁用、连续成功 2 次恢复；`proxy.exit_lookup`（默认开）在测活成功后经该代理通过 HTTPS 接口查一次出口国家/省/ISP，用来展示与按地区分组——一个节点每 6 小时最多查一次。测试里不要打开它。

面板与 `/v1/*` 共用同一个 `api_key` 鉴权（Bearer），未配置 `api_key` 时 fail-closed 返回 503。

## Docker

```bash
cp config.example.json config.json   # 改成自己的 api_key
mkdir -p auths data
docker compose up -d                 # 默认拉取预编译镜像；如需本地构建，在 docker-compose.yml 注释 image 并启用 build 后执行 docker compose up -d --build
```

镜像默认以 uid 10001 运行，挂载目录属主不对时按 `docker-compose.yml` 里的注释处理（`PUID/PGID` 或 `chown`）。
容器内用 `CAPY2API_LISTEN=0.0.0.0:8791` 放开监听。

## 面板接口（`/panel/api/*`，Bearer 主密钥）

```
GET  /panel/api/overview            账号表、池状态、免费模型、server 快照、version
GET  /panel/api/models              免费模型列表
GET  /panel/api/usage               每账号用量与余额
GET  /panel/api/config              模型策略 + 池参数（含 writable）
POST /panel/api/config              保存模型策略（ads_only / allow / hidden / allow_unknown）
POST /panel/api/accounts/add        粘贴凭证添加
POST /panel/api/accounts/import     本机 profile 导入
POST /panel/api/login/password      邮箱 + 密码登录
POST /panel/api/login/start         发送邮箱验证码
POST /panel/api/login/verify        验证码登录
POST /panel/api/accounts/{uid}/test            连通性测试（会回填 device_id / api_key）
POST /panel/api/accounts/{uid}/device/enroll   绑定码流程创建设备
POST /panel/api/accounts/{uid}/enable|disable  启用 / 停用
POST /panel/api/accounts/{uid}/remove          删除账号并释放缓存客户端
GET  /panel/api/logs                内存日志（?ch=chat|tunnel|sys&limit=N）
GET  /panel/api/request_metrics     请求计数 + 最近请求 + 归档统计
GET  /panel/api/request_logs        归档查询（outcome / model / account / client_ip / from / to）
GET  /panel/api/keys                具名密钥列表（脱敏）
POST /panel/api/keys                保存具名密钥列表（空密钥按同名继承）
GET  /panel/api/proxies             代理池快照（节点 / 绑定 / 健康设置，凭据脱敏）
POST /panel/api/proxies             批量添加（body: {lines}：URI 行 / base64 订阅 / Clash 配置）
POST /panel/api/proxies/warp        注册并添加一个 WARP 节点
PATCH  /panel/api/proxies/{id}      改名称 / 地址 / 密码 / 启用
DELETE /panel/api/proxies/{id}      删除（仍有账号绑定时 409）
POST /panel/api/proxies/check       全部检测（入队，异步探测）
POST /panel/api/proxies/{id}/check  检测单个节点
PUT  /panel/api/proxies/health      测活设置（url / interval / timeout / 阈值 / 绑号上限 / 改绑分钟）
PUT  /panel/api/accounts/{uid}/proxy 账号出口绑定（mode: random|direct|fixed|region）
```

## 与上游的差异

- `/panel/` 前端整体重写：`internal/panel/index.html`、`app.js`，新增 `theme.js`（首屏主题预热，CSP 下用外链脚本）。
- `Deps` 新增 `Version` 字段，`/panel/api/overview` 返回 `version`，侧栏显示；`cmd/server` 注入 `appVersion`。
- 新增 `internal/proxypool`（自 workbuddy2api-panel 移植：订阅解析 / Clash / WARP 隧道 / 出口画像 / 地区分组 / 固定地区绑定）与 `internal/safefile`（原子落盘 + BOM/坏文件回退）。
- 新增 `internal/proxypool/route.go`：把出口选择接到普通 `http.Client` 上（ctx 的 uid 优先，其次 `Authorization` 里 Clerk 会话 JWT 的 `sub` 声明；登录等无 uid 出站用 `WithPinnedProxy`）。
- 各客户端接入出口：`upstream.Client`、`publicapi.Client`、`realtime.Dial`/`Hub`、`devicetunnel`、`capyauth.Manager` 全部经 `proxypool.Manager.WrapClient`。
- 面板新增「代理池」视图、账号行出口下拉、加号弹窗「本次登录出口」；新增 `/panel/api/proxies*`、`PUT /panel/api/accounts/{uid}/proxy`；配置新增 `proxy.exit_lookup`。
- 账号删除时顺带解除它的代理绑定。
- 新增 `GET /panel/theme.js` 路由。
- 新增 `Dockerfile`、`docker-compose.yml`、`.dockerignore`、`AGENTS.md`、发版工作流 `binaries.yml`。
- 后端接口、转发逻辑、协议层与上游一致；`go.mod` 模块路径改为 `github.com/misakano7545/capy2api-panel`。
- 面板样式与令牌来自 [workbuddy2api-panel](https://github.com/misakano7545/workbuddy2api-panel)（含少量本仓不使用的规则，未逐条裁剪）。

## 安全与能力增强

本网关包含以下安全加固与协议能力：

- **免费模型守卫 fail-closed**：免费模型发现失败或返回空列表时直接拒绝请求，不再默认放行；路由接口中未勾选的条目会被过滤，不计入免费列表。
- **内置设备隧道默认启用并加固**：默认开启内置设备隧道且 `allow_bash: false`；工作区路径解析防符号链接逃逸；bash 输出限制在 1 MiB 以内；重连流程消除数据竞争；上报真实的运行时 `OS/Arch`。
- **OpenAI `/v1/responses` 思考输出**：流式与非流式响应均支持透出模型的 reasoning 输出。
- **工具调用参数严格 Schema 校验**：基于 `github.com/google/jsonschema-go/jsonschema`（支持 Draft 2020-12 / Draft-07 及 OpenAPI 3.0 `nullable: true` 兼容）严格校验 `tool_calls` 参数，校验失败时携带错误反馈自动触发纠正重试。
- **HTTPS 代理出口地理查询**：代理出口国家/地区查询改用 HTTPS 接口，替代明文 HTTP 的 `ip-api.com`。
- **会话淘汰自动清理上游 jam/thread**：粘性会话过期或被淘汰时，尽力自动清理对应的上游 jam/thread，减少残留会话堆积。
- **网络与面板访问加固**：宿主机默认仅监听回环地址 `127.0.0.1:8791`（Docker 镜像内通过 `CAPY2API_LISTEN=:8791` 放开容器监听，Compose 默认映射 `127.0.0.1:8791:8791`）；面板鉴权增加速率限制与安全响应头；远程媒体拉取同时兼容代理出口与 SSRF 防护。

## 能做什么

- `POST /v1/chat/completions` —— OpenAI Chat Completions，流式与非流式，UTF-8 无损
- `POST /v1/messages` / `POST /v1/messages/count_tokens` —— Anthropic Messages 协议兼容（Claude Code / Anthropic SDK，支持 `x-api-key`、tool_use/tool_result、流式 thinking/text/tool_use 块）
- `POST /v1/responses`（及 `/responses`）—— OpenAI Responses 协议兼容（input 条目数组、instructions、function tools/function_call_output、命名 SSE 事件）
- **图片与通用文件附件** —— OpenAI Chat `image_url` / `file`、Responses `input_image` / `input_file`、Anthropic `image` / `document`（base64 data URI、内联 `file_data` 或公网 http(s) URL），支持 PNG/JPEG/GIF/WebP/AVIF/HEIC/SVG 图片与 HTML/SVG/PDF/文本/JSON 等任意文件；网关经 `/api/v1/files` presign 上传后把附件带入 Capy 消息（三种协议均已实测）。支持跨轮历史附件重建（重建 jam、换号或上下文压缩时按配额重传）以及协议嵌套来源（Anthropic `tool_result` / `document source.type=content`、Responses `function_call_output` 内嵌图片/文件）；同内容附件真去重并保留文件名别名与出现次数（同一内容只上传并引用一次，别名与次数由提示词附件说明传递，避免上游拒绝重复 `fileId`）
- `GET /v1/models` / `GET /v1/models/{model}` —— 自动发现当前账号的免费模型（只返回上游身份字段；模型能力边界由上层 AI Agent 自行声明，网关不硬编码 `modalities`/`supports_vision`/`supports_reasoning`）
- `GET /healthz` / `GET /status` / `GET /metrics` —— 探活与账号池状态（`/status`、`/metrics` 仅接受主 API key；账号 UID 在 `/status` 脱敏、在 Prometheus 标签中哈希）
- **`/panel/` 管理面板** —— 账号增删启停、健康探测、模型策略，同一个 API key 鉴权（未配置 API key 时 fail-closed 返回 503）
- **面板内直接登录加号** —— 支持邮箱 + 密码，也支持邮箱验证码（两种方式均已端到端实测），不需要桌面端、不需要 Windows；登录后若账号没有 `device_id`，自动走设备绑定码流程创建设备并启动设备隧道（失败只返回 `warnings`，不阻断登录）
- **原生 SSE** —— 走 Capy 官方公开 API（`/api/v1`）读流，轮次结束信号精确
- **面板日志** —— 运行日志（按对话/隧道/系统分通道）+ 请求指标 + 可选的 JSONL 归档
- **设备隧道** —— 服务器自己当在线 Capy 设备，不依赖桌面端
- 多账号轮转：加权随机 / 轮询 / 顺序耗尽，带冷却、熔断、连败降权
- 会话粘性：同一对话复用同一个 Capy thread
- **只反代免费模型**：付费模型一律 403，不会打到上游

> 流式输出优先接 Capy 桌面端 realtime WebSocket：同时解析 `reasoning-delta`、直接文本块
> （`text-start`/`text-delta`/`text-end`）与 `message_user` 工具参数增量，思考增量作为
> `delta.reasoning_content`、答案作为 `delta.content` 实时下发；两条文本通道按前缀对账去重，
> `message_user` 的 `final`/`needs_you` 都视为终态。公开 API SSE 仍用于权威收尾与事件游标。
> 详见 `docs/PROTOCOL.md` §9.3、§11。`CAPY2API_REALTIME=0` 可回退纯 public SSE。
>
> 客户端传入 OpenAI `tools` 时，网关用提示词级 JSON envelope 桥接：模型只输出约定 JSON，
> 网关做 schema 校验后转换成标准 `tool_calls`（流式/非流式均支持）；参数非法时带错误反馈单次重试，
> 仍失败返回 `invalid_tool_call`，不会把畸形 JSON 当普通文本泄漏或执行不完整参数。解析同时支持前后夹杂说明文字/代码围栏的平衡 JSON 对象恢复、标准 OpenAI `tool_calls` / `function_call` 形状，纠正提示会附带截断的参数 schema。详见 `docs/PROTOCOL.md` §11。
>
> 附件输入（2026-12-18 通用化）：三种协议都从当前最新 user turn 提取图片与文件（OpenAI Chat `image_url`/`file`、OpenAI Responses `input_image`/`input_file`、Anthropic `image`/`document`），
> 支持 `data:` URI、内联 base64（`file_data`/`data`/Anthropic `source.base64`/`source.text`）与公网 http(s) URL（远程拉取 20s 超时、单个 20MB、每轮最多 8 个/总 40MB、并发解析上限 4，按媒体类型+内容去重；拒绝内网/回环、CGNAT/Tailscale `100.64/10` 等特殊网段，并校验响应声明与实际字节，不一致即拒绝）。
> 图片块必须是真实图片字节（SVG 须为合法 XML 根 `<svg>`）；文件块保留合法声明的 MIME（如 `text/html`、`image/svg+xml`、`application/pdf`、`text/plain`、`application/json`），空声明回退嗅探/扩展名；MIME 去参数并校验 token 防止 header 注入，文件名去路径/控制字符并限长 200 字节（UTF-8 安全）。
> 网关不渲染/执行附件，只先 `POST /api/v1/files` 申请 presign 再直传字节，随后把完整文件描述符随消息发给 Capy。
> `file_id` 引用（网关无法代下载的托管文件）返回明确 400，提示改用内联 base64/`file_data` 或公网 URL。详见 `docs/PROTOCOL.md` §11.11。
>
> 流式保活与兜底：流式响应在等待上游超过 `server.heartbeat_interval`（默认 10s，0 关闭）时发送
> `: keepalive` SSE 注释（不携带数据、不会被当成 token）；公开 SSE 的纯 `heartbeat` 事件也不会刷新
> 无进展看门狗。整轮只有思考、没有正文与工具调用时，`server.reasoning_as_content`（默认开启，
> `CAPY2API_REASONING_AS_CONTENT=0` 关闭）会把思考文本作为正文下发；强制 `tool_choice` 时不做该兜底。
> 对话区分：自动按“最早一条 user 消息 + 客户端回传的 assistant 消息血缘”识别会话，新开对话会创建
> 新的 Capy jam（带首条消息标题），同一对话后续轮次只发新增 user/tool 输入、不再重复发送 system prompt；
> 也支持 `X-Capy-Session` / `X-Session-ID` / `conversation_id` / `prompt_cache_key` 等显式会话键。
> 会话命名空间包含客户端指纹（请求路径 + `Originator` + `User-Agent`）与 API key 名：DSH 和 Codex 等
> 多个工具共用一个 API key、甚至发出相同 `Session-ID` 时也不会共享同一个 jam；自动会话优先按完整历史
> 摘要消歧，多个候选无法精确匹配时新开 jam，避免“问 A 回 B 的上一句”。公开 SSE 在 transcript 早停后
> 下一轮会先把游标重锚到最新事件，上一轮尾部事件不会重放成新回答。
> 旧的 `pool.default_session` 已改为仅在 `force_default_session=true` 时生效，避免把不同对话合并。
>
> 工具策略与错误分级：`tool_choice`（`auto` / `none` / `required` / 指定函数）与 `parallel_tool_calls=false`
> 生效；强制调用工具时普通文本不会先泄漏给客户端，而是纠正重试一次。请求级错误（HTTP 400/4xx 校验、
> 取消、`invalid_tool_call`）快速失败，不轮转账号、不惩罚账号池。请求体默认上限 32 MB
> （`server.max_body_mb` / `CAPY2API_MAX_BODY_MB`），超限显式返回 413 `request_too_large`。
> 流式请求带 `stream_options.include_usage=true` 时会在 `[DONE]` 前追加 usage 帧。流式回合在终态帧前
> 最多等待 350ms 做有界 usage 回填（`fetchTurnUsageBounded`），超时即发终态，token/cache 统计由异步
> collector 以 `upstream.usage_fetch_timeout`（默认 4s，含两次尝试间的 200ms 退避）继续回填；
> 非流式请求仍在返回前同步回填 usage，因此 Chat / Anthropic / Responses 的非流式 usage 不再恒为 0。
> 注意：上游未在 SSE 中给出 usage 时，流式 `include_usage` 帧仍可能为 0，统计以异步回填为准。
>
> 协议兼容层（2026-12-17 续）：三种入口共用同一套账号池、会话粘性、工具桥接、首字指标与错误分级。
> Anthropic 客户端把 Base URL 指向网关根地址（`ANTHROPIC_BASE_URL=http://<host>:8791`）、密钥用
> `x-api-key`（也接受 `Authorization: Bearer`），模型名填 Capy 免费模型（如 `particle/particle-1`）；
> `system` 可为字符串或文本块数组，assistant 的 `tool_use` 与 user 的 `tool_result` 会映射为内部
> 工具调用/工具结果消息；非流式返回 thinking/text/tool_use 内容块，流式按
> `message_start` → `content_block_start/delta/stop` → `message_delta` → `message_stop` 发事件。
> OpenAI Responses 客户端把 Base URL 指向 `http://<host>:8791/v1`；`input` 支持字符串或
> message/function_call/function_call_output 条目数组，流式按 `response.created` →
> `output_item.added` / `output_text.delta` 或 `function_call_arguments.delta` → `response.completed`
> 发送事件，失败时发 `error` + `response.failed`。Responses 支持 `previous_response_id` 服务端续聊：
> 网关把成功响应的 `resp_...` 映射到原会话粘性键（按 API key 隔离，TTL 同 `pool.sticky_ttl`，默认 30m），
> 找不到或已过期返回 400 `invalid_request`；`pool.session_persist` 开启且配置了 `data_dir` 时映射定期
> 原子落盘到 `<data_dir>/responses.json`（5s 刷新 + 退出时 flush），重启后仍可续聊。
>
> 速度与缓存（2026-12-17 续）：每个账号懒创建并复用一个常驻 realtime WebSocket Hub
> （`realtime.persistent` 默认开启，多 jam 订阅复用同一连接）；sticky 会话快照落盘到
> `<data_dir>/sessions.json`（`pool.session_persist` 默认开启），重启后按 lineage 恢复暖对话；
> `upstream.prewarm_jams`（默认 0，162 设为 1）在后台为账号/模型保留已完成初始化回合的空白 jam，
> fresh 请求优先消费；`/status.cache` 与 `/metrics` 暴露命中率、input/cache_read、上下文用量与空闲分桶，
> 面板请求表新增缓存/上下文列。`server.cache_metrics`、`server.compact_warn_tokens`、
> `server.compact_rotate_tokens`、`upstream.system_change_action`（默认 `rebuild`）、
> `pool.sticky_wait_timeout`（默认 1.5s）、`upstream.send_via`（默认 `app`）可调。

### 流式请求与长会话

- `upstream.prewarm_jams` 默认关闭。启用后可设置 `upstream.prewarm_model` 为单个模型 ID，留空则不限制模型。预热会额外创建上游会话；未确认初始化回合结束时走普通新建流程。
- Responses 的 `reasoning.effort`、Chat 的 `reasoning_effort`、Messages 的 `output_config.effort` 只作用于当前请求。Particle-1 映射至 low/medium/high；DeepSeek V4.1 Flash Ads、GLM 5.3 Flash Ads 映射至 low/high/max（medium → high，xhigh → max）。none/minimal 使用最低档，不代表关闭思考。未知模型沿用 `upstream.reasoning_mode`。
- `upstream.max_prompt_chars` 按 UTF-8 **字节**计，默认 120000，并非模型上下文窗口。优先保留指令与最新输入；无法容纳时返回 `prompt_too_large`。Responses 可用 `previous_response_id` 延续同一会话（映射 5s 周期 + 退出时原子落盘 `<data_dir>/responses.json` 并保留 `.bak`，重启后可续聊；未知/过期 id 返回 400），跨重启或未命中时仍需回传历史。
- 回合结束后从 app API 回填 assistant 用量并随响应返回（`upstream.usage_fetch_timeout` 默认 `4000ms`，设为 `0` 关闭；两次尝试间隔 200ms）；超时或上游未提供用量时计数可能为 0。流式终态默认不再同步等待 usage（`upstream.streaming_usage_wait` 默认 `0`；可用 `streaming_usage_wait_by_model` 按模型前缀覆盖，最长前缀优先），非流式仍同步回填。如需流式终态前等待有界回填，可配置正时长（例如 `"streaming_usage_wait": "150ms"`）。流式输出中断会报告错误，收到部分正文不代表回合完成。
- **流式稳健性与模型差异**（2026-12-17 续）：`streamViaPublic` 在 SSE 断流/异常 EOF/5xx 时会携带 `after=<lastEventID>` 重连（最多 3 次、间隔 150ms），复用同一 `Accumulator` 继续对账，已下发的前缀不会重复；4xx、事件级错误和 stall 不重试。`realtime.subscribe_wait` 默认 `0`（非阻塞检查订阅就绪，不增加首字延迟；可设正时长换取更强首包保证），`realtime.terminal_only_models` 默认 `["deepseek/"]`（可用 `[]` 或 env `CAPY2API_REALTIME_TERMINAL_ONLY_MODELS=none` 关闭），控制是否忽略 provisional `text-delta`。`reqlog` 新增 `content_chunks` / `reasoning_chunks` / `last_content_ms` / `stream_gap_ms` / `stream_reconnects` / `stream_one_block` / `stream_divergences`，日志有 `stream stats` 行（带 request_id）；`/metrics` 暴露 `capy2api_stream_divergences_total`、`capy2api_stream_single_block_turns_total` 与按模型的 `capy2api_model_ttft_p50_ms`/`p95`。注意：DeepSeek 等模型正文最终快照可能只能整块到达（reasoning 仍逐块流式）；网关无法为上游未提供的 token 增量凭空造流，流式兜底路径已设 30s 写超时，慢客户端会断开而不再阻塞 Hub/请求。
- **安全与稳定性加固**（2026-12-18 审计 10 项）：模型策略/命名 API key 更新经配置锁 + 快照，`Config.Save` 使用临时文件 + fsync + 0600 + rename 原子写；Realtime Hub 对慢订阅者满队列直接丢弃并计数 `slow_drops`，不再阻塞 readLoop；远程图片拉取拦截 CGNAT/Tailscale 与保留网段并校验 MIME/魔数；`/status`、`/metrics` 仅接受主 key，面板未配置 key 时 503 fail-closed，`/status` 账号 UID/邮箱等脱敏；上传声明阶段的 5xx/传输错误/畸形响应与缺字段 target 统一归为账号中立的 `fileUploadError`；Responses 映射持久化并改为堆+链表 O(log n) 过期/淘汰；出站 public API client 缓存有 64 项/30 分钟上限并在删号时释放。详见 `docs/OPTIMIZATION_BACKLOG.md` 末尾 2026-12-18 条。
- **审计加固二轮（2026-12-18，10 项 + 任意附件）**：命名 API key 增加稳定 `scope`（`key-<sha256 前16字节>`，改名不串会话，主 key 固定 `default`）并严格校验配置（禁止保留名 `default`、重名/撞主 key/非法并发与 RPM 拒绝启动或保存）；附件解析通用化为图片与任意文件，支持 HTML/SVG/PDF/文本等并加固 MIME/文件名/字节校验，`file_id` 明确 400；SSE 写入失败通过 `sseStream.onWriteErr` 取消上游并停止心跳（首次失败只回调一次）；Responses 持久化新增 `saveMu`、损坏回退 `.bak`、临时文件 fsync/rename、过期堆压缩及内存磁盘合并加载；Realtime Hub 订阅支持最多 3 次重试与丢失检测（`realtimeResubscribes` 指标），slow drop 改为进程级计数；新增缓存亲和选号（`pool.cache_affinity` 默认开，同一前缀哈希优先路由到上次缓存命中的账号，TTL 6h/2048 条上限，`capy2api_cache_affinity_*` 指标）；Prometheus 全量补齐 HELP/TYPE、标签转义并新增按模型 cache/stream 指标与进程级指标，`/status.stream_diagnostics` 增加 `realtime_slow_drops_total`/`realtime_resubscribes`/`invalid_tool_calls_total`；工具名排序去重、正文含 sentinel 的普通散文不再误判 `invalid_tool_call` 并计数非法调用。详见 `docs/PROTOCOL.md` §11.11 与 `docs/OPTIMIZATION_BACKLOG.md` 末尾。

- **审计加固三轮（2026-12-18，10 项）**：缓存亲和表改为严格上限 + LRU/TTL 并接入负载/容量感知选号；命名 API key 面板保存热更新保留 `keyState` 运行态，`Config.Save` 校验 `api_keys`，保存失败回滚配置与运行时；附件预算前置到解析/流式累计/请求级共享预算与并发控制，同内容真去重保留文件名别名与出现次数（单次上传单次引用，别名/次数写入提示词附件说明），历史轮与 Anthropic/Responses 嵌套工具输出附件可还原；模型解析/白名单/Key 模型限制/`tool_choice`/工具定义/基础消息校验前移到附件下载之前；Responses 主文件损坏不覆盖 `.bak`、损坏文件隔离并支持恢复→保存→再损坏循环；Prometheus `_total` 改为进程生命周期单调累计计数器，窗口统计仅用于 `/status` 与 `_window`/gauge；Realtime Hub 订阅改为延迟上游退订 + grace 复用、订阅表上限、重试/超时/退订/限流指标与 timer 清理；附件 MIME 规范化按声明/魔数/扩展名优先级判断（JSON/Markdown/CSV 不再误判 `text/plain`，严格校验 SVG 并拒绝 HTML 伪装）；流式尾部默认移除 350ms usage 同步等待并限制后台缓存收集并发（8，满则计数丢弃）。详见 `docs/PROTOCOL.md` §11.12 与 `docs/OPTIMIZATION_BACKLOG.md` 末尾。
- **流式尾部配置示例**：

```jsonc
"upstream": {
  "streaming_usage_wait": "0s",            // 默认 0：终态前不等 usage；可设 "150ms" 等有界值
  "streaming_usage_wait_by_model": {
    "deepseek/": "150ms"                   // 按模型前缀覆盖，最长前缀优先
  }
}
```

注意：默认 `0` 时若上游公开 SSE 不携带 usage，客户端在流式响应里看到的 usage 可能为 0；usage 仍由后台 collector 异步补记到请求日志与指标。公开 SSE 本身在最后一个正文增量后可能仍有约 0.5–1.0s 的终态确认延迟，网关无法伪造上游终态事件。

## 快速开始

### 1. 加账号

三种方式，按方便程度排：

**① 面板里直接登录**（最省事，无需桌面端）

打开 `http://<host>:8791/panel/`，输入 API key，在「账号登录」填邮箱 + 密码。
gateway 直接向 Clerk 换到 session，并从组织的设备列表自动补上 `device_id`；
如果组织下没有可用设备，登录流程会自动走绑定码流程创建设备并启动设备隧道（要求 `device_tunnel.enabled=true`），
响应里带 `device_enrolled` / `tunnel_started` / `warnings`；也可稍后在面板手动点「绑定设备」。
仅能登录已存在的账号——Clerk 注册要求 captcha。

**② 从本机 Capy 导入**（gateway 跑在有 Capy 的 Windows 上时）

打开面板 → 「本机导入」，或命令行：

```powershell
go build -o capy2api-import.exe ./cmd/import
.\capy2api-import.exe -profile "$env:APPDATA\Capy" -auths .\auths
```

导入工具用 DPAPI + AES-256-GCM 解开 Capy 的 safeStorage 凭证，
取出长期 client JWT 写入 `auths/`。**这个目录就是账号钥匙，别提交、别外传。**

**③ 跨机粘贴**

在没有 Capy 的机器上执行 `capy2api-import.exe -dump`，把输出的 JSON
粘进面板「粘贴凭据」。`-dump` 是唯一会把 client JWT 打到 stdout 的地方，
因为跨机搬运只能这么办。

### 2. 预检

```powershell
go build -o capy2api-verify.exe ./cmd/verify
.\capy2api-verify.exe -auths .\auths
```

```
[ok] token exchange  782 bytes in 1.7s   azp=capy://app
[ok] /app/me         user_*** <***>
[ok] /app/models     63 models
[ok] /app/.../jams   N threads
```

### 3. 起服务

```bash
go build -o capy2api ./cmd/server
./capy2api -config config.json
```

首次运行会生成 `config.json` 并打印一次随机 `api_key`。

### 4. 调用

```bash
curl http://127.0.0.1:8791/v1/chat/completions \
  -H "Authorization: Bearer $CAPY_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"particle/particle-1",
       "messages":[{"role":"user","content":"你好"}]}'
```

Anthropic Messages / OpenAI Responses 调用示例：

```bash
# Anthropic Messages（Claude Code 等可设置 ANTHROPIC_BASE_URL=http://<host>:8791）
curl http://127.0.0.1:8791/v1/messages \
  -H "x-api-key: $CAPY_API_KEY" -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{"model":"particle/particle-1","max_tokens":256,
       "messages":[{"role":"user","content":"你好"}]}'

# OpenAI Responses
curl http://127.0.0.1:8791/v1/responses \
  -H "Authorization: Bearer $CAPY_API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"particle/particle-1","input":"你好"}'
```

## 只服务免费模型

```jsonc
"models": {
  "ads_only": true,       // 自动发现当前账号的免费模型
  "allow": [],            // 非空则手动指定，覆盖自动发现
  "allow_unknown": false  // false = 付费模型一律 403
}
```

免费模型分两档，判定来源不同，必须合并两个接口：

| 档位 | 判据 | 数据源 |
|---|---|---|
| Capy 免费 | `pricing.input == 0 && pricing.output == 0` | `GET /app/models` |
| 广告支持免费 | id 以 `-ads` 结尾 | `GET /app/orgs/{org}/models/routing` |

细节见 [`docs/PROTOCOL.md`](docs/PROTOCOL.md) 第 4 节。

## 日志

面板里有三块：

| 位置 | 内容 | 来源 |
|---|---|---|
| 运行日志 | 最近 1000 行，按「对话 / 隧道 / 系统」分通道筛选 | 内存环形缓冲，始终开启 |
| 运行指标 | 完成数、成功率、平均耗时、进行中，以及最近 100 条请求 | 内存，始终开启 |
| 请求归档 | 按结果/模型/账号/IP 查询历史请求 | 磁盘 JSONL，**默认关闭** |

归档打开方式：

```jsonc
"log": {
  "archive": true,      // 写 <data_dir>/logs/requests-YYYYMMDD.jsonl
  "retention_days": 7,  // 按天清理
  "max_mb": 64          // 总量上限，超了删最旧的
}
```

**归档只写元数据**：时间、请求 id、模型、账号（uid 后 8 位掩码）、状态码、
结果、耗时、首字节时间、响应字节数、错误码、来源 IP、User-Agent。
**不写提示词、不写回复、不写任何凭证。** 队列满时丢弃并计数，不会阻塞请求。

首字延迟（`ttft_ms`）按模型流式输出的第一个增量计算（首个 `reasoning_content`、`content` 或 `tool_calls`）；
首字节（`ttfb_ms`）仍单独保留为 HTTP 响应体首字节时间。日志/面板把**上游首帧**（`first_frame_ms`，
只统计带推理/正文/工具负载的增量，不再把 `turn-start`/`status`/`heartbeat` 当成首帧）、
**思考首字**（`first_reasoning_ms`）与**正文首字**（`first_content_ms`）分开记录；`/status` 与 `/metrics`
分别暴露总体与按账号的 `ttft_p50_ms` / `ttft_p95_ms`（账号行 `ttft_p50_ms` / `ttft_p95_ms` / `ttft_samples`），
选号速度因子优先使用账号首字延迟（无样本时回退整段耗时）。
公开 API SSE 对最终答案仍可能在收尾时整段回报，实时 reasoning/content 增量依赖 realtime WebSocket 通道；
`particle/particle-1` 等直接以 `text-delta` 吐正文的模型可逐块流式下发，public SSE 断流时网关会按
cursor 自动重连续读；DeepSeek 等只在终态 `message_user`/`transcript` 给正文的模型仍可能整块到达
（reasoning 仍实时透出）。可通过 `realtime.terminal_only_models` 调整是否忽略 provisional `text-delta`，
并查看 `stream_one_block` / `content_chunks` 判断某个模型是否真正逐块流式。

## 文档

- [`docs/PROTOCOL.md`](docs/PROTOCOL.md) —— 逆向出的完整协议：
  两级 token 与 `azp` 陷阱、`/app` 路径前缀、头族、事件结构、
  `message_user` 工具、免费模型双源判定、三个模型的差异与去重
- [`docs/DEPLOY.md`](docs/DEPLOY.md) —— 部署与运维、systemd 沙箱、升级、换账号
- [`capture/README.md`](capture/README.md) —— 抓包套件使用说明

## 目录

```
cmd/
  server/      主程序（HTTP + 面板）
  import/      从 Capy 桌面端导入账号（Windows），-dump 供跨机搬运
  verify/      协议预检 / 只读自检
internal/
  capyauth/    Clerk：client JWT → session JWT，以及无头密码/验证码登录
  capyprofile/ 读取本机 Capy profile（DPAPI 解密，带平台构建标签）
  devicetunnel/ 设备隧道：让服务器自己成为在线 Capy 设备
  panel/       管理面板：账号 CRUD、登录、模型策略、日志
  publicapi/   Capy 官方公开 API：原生 SSE 流、消息、文件、用量
  reqlog/      请求级指标与 JSONL 归档（脱敏）
  upstream/    Capy 业务 API 客户端（/app）、事件解析、模型与设备列表
  realtime/    Capy realtime WebSocket 早期流（reasoning / 直接 text-delta / message_user 解析与去重）
  pool/        多账号池
  server/      OpenAI 兼容面（含会话键/暖对话、TTFT、tools 桥接）
  store/       账号持久化
  config/      配置（含可读时长类型）
capture/       mitmproxy 抓包套件
docs/          协议与部署文档
```

## 已知限制

- **流式依赖 realtime 早期通道**：公开 API SSE 对最终答案仍是整段回报；实时 `reasoning_content` /
  `content` 增量来自桌面端 realtime WebSocket，且无法提供上游未暴露的 token 级元数据（如逐 token logprobs）。
  流式终态默认不再同步等待 usage（`upstream.streaming_usage_wait` 默认 `0`），因此上游公开 SSE 未携带 usage 时流内 usage 可能为 0；
  需要终态前回填可配置 `streaming_usage_wait` 或 `streaming_usage_wait_by_model`。公开 SSE 在最后正文增量后仍可能有约 0.5–1.0s 的终态确认延迟。
- **工具调用是提示词级桥接，不是 Capy 内部工具透传**：客户端 `tools` 被映射为文本 JSON envelope，
  网关校验后返回标准 `tool_calls`；Capy agent 自身内置工具（bash/read/write 等）不暴露给客户端，
  且模型偶尔不遵守 envelope 时只能单次纠正重试后报 `invalid_tool_call`。
- **附件边界**：图片/文件均支持内联 base64、`data:` URI 与公网 http(s) URL（禁 loopback/private/link-local 等非公网地址）；
  `file_id` 托管引用不支持（网关无法下载，返回明确 400，请改用 `file_data`/内联 base64 或公开 URL）。
  网关只负责把 HTML/SVG/PDF/文本等任意文件上传给 Capy，不在服务端渲染或执行附件内容；能否读取附件取决于上游模型与 Capy 设备侧能力。
- **run 在设备上执行**：thread 绑定 `deviceId`，agent 会在该设备上跑。登录时会优先从组织已有设备中挑一台；
  如果该组织下还没有设备，登录流程会自动走绑定码流程创建设备并启动设备隧道（要求 `device_tunnel.enabled=true`），
  也可在面板点「绑定设备」手动触发；不需要先在组织里有一台桌面端设备。
- **不能注册**：Clerk 的 sign-up 要 captcha。
- **建线程走 `/app`（网关已处理）**：公开的 `POST /api/v1/threads` 要求 project，而免费账号
  的组织里通常没有 project；网关内部改为调用无 project 的 `/app/orgs/{org}/jams` 建线程，已实测可用。

`.gitignore` 挡住的目录：`auths/`（账号 client JWT）、`config.json`（api_key）、
`_test/`、`dist/`、`capture/out/`（抓包原始数据）、`data/`。
