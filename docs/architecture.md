# pagent 架构

## 总览

```
                     ┌──────────────────── 浏览器 ────────────────────┐
                     │ Vue 3 + Vite SPA（构建产物 go:embed 进宿主）     │
                     │ 聊天 / 技能 / 文件库 / 自动化 / 设置             │
                     └──────┬──────────────────────────┬──────────────┘
              REST JSON     │                          │ SSE（pi 事件 verbatim 转发）
                            ▼                          ▼
┌──────────────────────────── :18260 Go 宿主（cmd/pagent）───────────────────────────┐
│ internal/server（HTTP API）                    internal/（领域模块）                 │
│  ├─ /api/chat/*（prompt/abort/sessions） ────► agent：pi 子进程 RPC 监管            │
│  │    /api/chat/events（SSE）                    （Manager/Session，JSONL 协议）     │
│  ├─ /api/policy + /api/bridge/policy ────────► policy：预设 + allow/deny 裁决       │
│  ├─ /api/fs/*（list/read/write/…）───────────► nasfs：路径围栏（workdir rw，        │
│  │                                               配置根 ro/rw，library 根 ro）      │
│  ├─ /api/skills ─────────────────────────────► skills：内置层 + 已安装层            │
│  ├─ /api/search + /api/embed* ───────────────► search：SQLite 向量索引 + embedcfg   │
│  ├─ /api/library* ───────────────────────────► library：library.json 选中根         │
│  ├─ /api/automations* ───────────────────────► automation：每分钟 tick 调度器       │
│  ├─ /api/tos/* ──────────────────────────────► tosbridge：RSA 登录 + 白名单代理     │
│  ├─ /api/models ─────────────────────────────► modelcfg：渲染 pi models.json        │
│  └─ /api/ui-prefs · /api/health · /api/version                                    │
└──────┬──────────────────────────────────────────────────────────┬──────────────────┘
       │ stdio JSONL（pi RPC，每个对话一个子进程；                  │ loopback HTTP
       │ 自动化任务另起短命子进程，--no-session）                    │（bridge 主动回调）
       ▼                                                          │
┌──────────────── pi（UPSTREAM 引脚 v1.7.0，独立二进制内嵌 Bun）────┴───────────────┐
│ Agent 内核：工具循环 / 会话 JSONL 树 / 压缩 / MCP（pi 直连 LLM 端点）               │
│ └─ bridge/dist/index.js（pi 扩展，编译后 JS、零运行时依赖，jiti 加载）              │
│      1. 策略门：tool_call → POST /api/bridge/policy（宿主不可达即 fail-closed）    │
│      2. project_trust：PAGENT_TRUST_AUTO=yes 自动应答，不阻塞 RPC                 │
│      3. 宿主工具：pagent_host_info · pagent_fs_* → /api/fs/*                      │
│                   pagent_search → /api/search · pagent_tos_* → /api/tos/get       │
└───────────────────────────────────────────────────────────────────────────────────┘

外部依赖：
  LLM 端点（OpenAI / Anthropic / Google 兼容）  ← pi 子进程直连（models.json）
  Embeddings 端点（OpenAI 兼容，独立于聊天模型）← 宿主直连（embed.cfg.json）：
      云端服务，或本地模型栈（pagent-embed.service，仅回环 :18261）
  TOS Web API（默认 http://127.0.0.1:8181）    ← 宿主代理（RSA 登录 + 文件管理委托读取）
```

宿主与 pi 之间只有两条通道：宿主→pi 的 RPC stdio，pi→宿主的 loopback HTTP
（bridge 主动发起）。pi 不依赖系统 Node（独立二进制内嵌 Bun）。

## 组件

| 组件 | 形态 | 职责 |
|---|---|---|
| 宿主 `bin/pagent` | Go 1.26 静态二进制（CGO_ENABLED=0，web 经 go:embed） | HTTP API、策略引擎、路径围栏、技能/会话/自动化管理、pi 子进程监管、语义索引、TOS 代理 |
| pi 运行时 `pi/` | 上游引脚的独立二进制 + 附属资源（verbatim + sha256） | Agent 内核：工具循环、会话（JSONL 树）、压缩、MCP；直连 LLM 端点 |
| bridge `bridge/` | 编译后的零依赖 JS（pi 扩展，tsc 编译，jiti 加载） | 策略门、project_trust 应答、宿主工具（fs / 搜索 / TOS / host info）、回复语言注入 |
| web `web/` | Vue 3 + Vite SPA | 聊天（SSE verbatim 渲染）、技能、文件库、自动化、设置 |
| 内置技能 `skills/builtin` | Agent Skills 目录（SKILL.md frontmatter） | 随包发布，只读层 |
| 本地模型栈 `scripts/local_embed.py` / `local_media.py` | systemd sidecar（pagent-embed.service，仅回环 :18261）+ ffmpeg/ffprobe | ONNX embeddings（BGE）适配器；媒体识别 worker（ASR/视觉 → OCR、物体标签、带时间戳转写） |

宿主侧 internal 模块：`agent`（RPC/会话文件）、`automation`、`config`、
`embedcfg`、`library`（选中根 + tos.session.json）、`modelcfg`、`nasfs`、
`policy`、`search`（indexer / job / media / store）、
`server`（按域拆分的 API 文件）、`skills`、`tosbridge`（登录 + fm 文件管理）、
`version`。

## 进程模型

```
pagent serve（systemd，User=pagent，:18260）
  ├─ HTTP：SPA + /api/*
  ├─ 每个对话一个子进程：pi --mode rpc -e bridge/dist/index.js
  │     --session-dir <SessionsDir> --model <默认模型>
  │     Env: PI_CODING_AGENT_DIR / PAGENT_HOST_URL / PAGENT_TRUST_AUTO=yes
  │          PAGENT_ROOT_DIR / PI_OFFLINE=1 / PAGENT_LOCALE_INSTRUCTION
  │     会话由 pi 持久化为 JSONL 树；宿主扫描首条用户消息提取标题供侧栏切换
  ├─ automation scheduler（宿主内 goroutine，启动即跑 + 每分钟 tick）：
  │     due 任务 → Spawn 短命 pi（--no-session，避免侧栏出现幽灵会话）
  │     → PromptAndWait（5 分钟上限）→ 结果写回 automations.json
  └─ pagent-embed.service（可选 sidecar，仅回环 :18261）：
        local_embed.py（ONNX/BGE embeddings 适配器）
        + local_media.py（媒体识别 worker，ffmpeg + 本地 ASR/视觉模型）
```

pi 事件被宿主视为不透明 JSON：请求/响应关联在 internal/agent 完成，其余
事件 verbatim 转发到 SSE。RPC 超时 30s（bootstrap/get_state 往返）。

## 对话数据流

```
浏览器 ──POST /api/chat/prompt──► 宿主 ──stdin JSONL prompt──► pi ──► LLM 端点
浏览器 ◄──SSE /api/chat/events──── 宿主 ◄──stdout JSONL 事件── pi（verbatim 转发）
需要确认时：pi 扩展 UI 请求 ──► 宿主 SSE ──► 浏览器对话框
            浏览器 ──POST /api/chat/ui-response──► 宿主 ──extension_ui_response──► pi
```

策略门是独立的旁路：每次工具调用，bridge 先回调宿主裁决（见下），裁决
通过后 pi 才执行工具；工具对宿主能力的访问（fs/搜索/TOS）再走 loopback
HTTP 回宿主对应 API，由围栏与白名单兜底。

## 策略引擎

每次工具调用：bridge `tool_call` 钩子 → POST /api/bridge/policy →
宿主按预设 + allow/deny 覆盖裁决：

- `allow`：放行
- `confirm`：pi 内对话框确认（有 UI 时，经 SSE + ui-response 往返）；
  无 UI 一律拒绝（fail-closed）
- `deny`：拒绝并附原因

预设：`read-only`（仅放行明确的只读工具，禁用 shell）/ `balanced`（默认，
只读和允许清单免确认，其余逐次确认）/ `full`（除 deny 清单全放行）。
deny 清单在所有模式下优先；宿主不可达时阻止工具执行。运行中的覆盖
（Settings 写 policy.override.json）优先于 config.json。

桥接进程通过 PAGENT_HOST_URL 回调 Go 服务，默认本机 + 实际监听端口。
分离部署时设置为桥接进程可访问的可信 pagent 地址。系统查询由 Go 服务
转发到设置中的 TOS 地址，换地址需要重新输入密码。

### 鉴权与凭据

- 所有 /api/*（health、SPA 壳与登录端点除外）必须通过鉴权：TOS 会话
  Cookie 透传（经 /v2/login/state 校验，短缓存）或本地管理口令
  （data/admin.json，PBKDF2，POST /api/auth/login 发会话 Cookie）。
- CSRF：变更请求须带 X-Pagent-Client 头并同源（Origin / Sec-Fetch-Site）。
- bridge 回调须带每子进程随机 token（X-Pagent-Token，经环境变量注入，
  随会话销毁），且只覆盖 bridge 实际调用的端点前缀。
- pi 子进程禁用全部内建工具（settings defaultTools: []），只保留围栏内
  的 pagent_* 工具；技能目录只读入围栏供 pagent_fs_read 读取 SKILL.md。
- models.json 以 0600 存储，apiKey 用 $PAGENT_MODEL_KEY_<i> 环境变量
  引用，密钥不落盘；TOS 口令以 data/.hostkey 派生的 AES-GCM 密封存储；
  tos.session.json 委托会话 12 小时过期。
- 确认对话框：2 分钟服务端超时即拒；未决请求重连重放、切会话/中止即取消；
  非交互执行（自动化）一律拒绝确认（PAGENT_INTERACTIVE=0）。

## 文件访问围栏（nasfs）

- 托管 workdir：读写
- config.json 的 FS roots：ro / rw
- library 页选中的共享根：只读（spawn 时并入围栏）
- 其余路径一律拒绝；bridge 的 pagent_fs_* 工具只是 /api/fs/* 的薄封装，
  围栏与策略引擎在宿主侧强制执行

## 语义索引（AI library）

用户在文件页选中共享根（library.json）并**手动开始**索引：索引不随宿主
启动自动运行，任务由显式触发，可中途 stop，低置信目录经 decision 端点
逐个询问是否纳入。文件按扩展名分类（document / audio / video / image /
other）：document 为纯文本 + 文本型 PDF，分块提取；媒体默认只按文件名
匹配——开启本地媒体识别后，媒体文件（≤1 GiB，45 分钟上限）经 ffmpeg
抽取交给本地 ASR/视觉模型，产出 OCR 文本、物体标签与带时间戳的转写并
入索引（`/api/library/media` 可取原始转写全文）。

Embeddings 端点独立于聊天模型（聊天模型通常没有 embeddings API）：
可为云端 OpenAI 兼容服务，也可用本地模型栈——pagent-embed.service 在
:18261 提供回环 ONNX/BGE 适配器，`/api/embed/local` 负责模型目录查询
与下载（经 `scripts/embed_catalog.py`）。向量存 SQLite（search.db，
modernc 纯 Go 驱动，CGO=0 兼容，WAL + busy_timeout），查询为暴力余弦
——NAS 个人量级数万块，单查询亚秒。

## 自动化

任务持久化为 automations.json（name/interval_m/prompt/enabled）。调度器
随宿主启动、每分钟 tick；执行时以当前默认模型另起短命 pi 子进程，
`--no-session` 且不落会话文件，最终助手回复作为运行结果存回任务。

## TOS 集成

tosbridge 移植已验证的 TOS web API 登录流程：预热 cookie → 取
X-Rsa-Token → RSA 加密密码 → 登录 → 携带轮换 CSRF token 请求。宿主持有
连接配置与凭据；`POST /api/tos/get` 是路径白名单的只读代理（bridge 的
pagent_tos_apps / pagent_tos_storage / pagent_tos_desktop 都经由它），
换 TOS 地址需重新输入密码。

**文件管理委托读取（fm.go）**：共享卷由 TOS 平台管理时，服务账号可能
没有文件系统权限。`/api/fs/read` 与下载在本地围栏拒绝（权限/不存在）
且路径已入索引时，回退走 TOS 文件管理 API（FMPage 分页列目录 /
FMReadContext 读取），凭据按优先级取：请求转发的浏览器 Cookie → 设置
的 TOS 账号 → tos.session.json（打开文件页时捕获的浏览器会话，0600，
是凭据）。后台索引扫描同样以用户身份进行，避免给服务账号开文件系统
授权。

## 打包布局（deb）

```
/usr/local/pagent/bin/pagent        Go 宿主
/usr/local/pagent/pi/…              pi 运行时（verbatim + sha256 引脚）
/usr/local/pagent/bridge/…          编译后的扩展
/usr/local/pagent/skills/builtin/…  内置技能（只读层）
/usr/local/pagent/{config.ini,pagent.lang,pagent.env,images/,init.d/,packaging-extras/}
/etc/pagent/config.json             首装种子（postinst，640）
/usr/local/pagent/data              状态目录（sessions、已装技能、pi-home、
                                    library.json / search.db / automations.json /
                                    ui.json / tos.session.json / embed.cfg.json …）
```

systemd 单元遵循 TOS 约束：专用用户、NoNewPrivileges、ProtectSystem=strict、
ReadWritePaths 仅状态目录；省略 Restart=/Requires=；MemoryDenyWriteExecute
必须保持 false（Bun 运行时需要 JIT）。

构建流（scripts/build.sh）：读 UPSTREAM 引脚 → 校验版本一致（config.ini
vs DEBIAN/control）→ 构建 web + bridge → 下载并校验 pi 双架构 → 交叉编译
宿主 → staging → pack_deb.py 打包 → sha256 + unpack_check / validate.py
自检。发布遵循 tos-app-build-guide 手册，CI 见 .github/workflows/。

## M0 验证清单

| # | 验证点 | 状态 |
|---|---|---|
| 1 | pi linux-x64 在 TOS（Ubuntu 22.04/glibc 2.35）运行 | ✅ 2026-12-02 |
| 2 | pi linux-arm64 在 ARM 机型运行 | 待 ARM 机（CI 已交叉构建 deb） |
| 3 | 独立二进制运行时加载外部 bridge JS（jiti） | ✅ RPC `get_commands` 含 bridge 注册的命令 |
| 4 | RPC 模式 + project_trust 编程应答不阻塞 | ✅ `PAGENT_TRUST_AUTO=yes` 下 get_state 即回 |
| 5 | 常驻内存（空载 RSS） | ✅ 宿主 7.3MB + pi 子进程 96.5MB |
| 6 | deb 生命周期（安装→启动→卸载→净化→重装） | ✅ TOS 设备实测 |
| 7 | open_path LAN 可达（`http://<NAS>:18260`） | ✅ 跨机 curl 验证 |

## 部署实测记录（TNAS x86_64, 2026-12-02）

- `dpkg -i` 干净安装：config 种子 → unit 装入 `/etc/systemd/system` → service
  active → :18260 监听 → health/version/策略端点行为正确。
- `dpkg -P` 净化：目录、专用用户全部清除，无残留。
- 策略端点实测：`read` → allow；`bash` → confirm（balanced 预设）。
- **TOS 特有坑**：TOS 用自家 app 安装器替换了 coreutils `install`
  （只认 `-path/-send/-start/-up`），postinst 必须用 cp/chmod/chown；
  手动 dpkg 安装没有平台的 unit 链接钩子，postinst 显式装入
  `/etc/systemd/system`。
