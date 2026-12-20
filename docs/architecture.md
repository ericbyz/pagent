# pagent 架构

## 总览

```
                     ┌──────────────────── 浏览器 ────────────────────┐
                     │ Vue 3 + Vite SPA（构建产物 go:embed 进宿主）     │
                     │ 聊天 / 技能 / 文件库 / 自动化 / 设置 / 登录层     │
                     └──────┬──────────────────────────┬──────────────┘
                            │ REST JSON                │ SSE（事件带序号，
                            │ + X-Pagent-Client 头      │ 重连带 Last-Event-ID）
                            ▼                          ▼
┌──────────── 鉴权 / CSRF 中间件（internal/server/auth.go）───────────────┐
│ 本地管理口令会话 Cookie（PBKDF2）· TOS 会话 Cookie 校验（/v2/login/state）│
│ 变更请求须同源 + 自定义头 · bridge 每子进程随机 token（仅限桥接端点前缀） │
└───────────────────────────────┬────────────────────────────────────────┘
                                ▼
┌──────────────────────────── :18260 Go 宿主（cmd/pagent）───────────────────────────┐
│ internal/server（HTTP API）                    internal/（领域模块）                 │
│  ├─ /api/auth/*（login/logout/password）────► 管理口令与网页会话                     │
│  ├─ /api/chat/*（prompt/abort/sessions） ────► agent：pi 子进程 RPC 监管            │
│  │    /api/chat/events（SSE 事件中枢）           （Manager/Session，JSONL 协议）     │
│  │    /api/chat/history（无子进程直读磁盘）      事件环形缓冲 + 空闲回收 + 续接       │
│  ├─ /api/policy + /api/bridge/policy ────────► policy：预设 + allow/deny 裁决       │
│  ├─ /api/fs/*（list/read/write/…）───────────► nasfs：路径围栏（workdir rw，        │
│  │                                              配置根 ro/rw，library 根 ro，        │
│  │                                              符号链接安全；无 OS 权限时委托 TOS） │
│  ├─ /api/skills ─────────────────────────────► skills：内置层 + 已安装层            │
│  ├─ /api/search + /api/embed* ───────────────► search：SQLite 向量索引 + embedcfg   │
│  ├─ /api/library* ───────────────────────────► library：library.json 选中根         │
│  ├─ /api/automations* ───────────────────────► automation：每分钟 tick 调度器       │
│  ├─ /api/tos/* ──────────────────────────────► tosbridge：RSA 登录 + 白名单代理     │
│  │                                              + 文件管理委托（list/read）          │
│  ├─ /api/models ─────────────────────────────► modelcfg：渲染 pi models.json        │
│  └─ /api/ui-prefs · /api/health · /api/version                                    │
└──────┬──────────────────────────────────────────────────────────┬──────────────────┘
       │ stdio JSONL（pi RPC，每个对话一个子进程；                  │ loopback HTTP
       │ 自动化任务另起短命子进程，--no-session）                    │（bridge 主动回调，
       │ 空闲 15 分钟回收，下次 prompt 自动 switch_session 续接      │ 带 X-Pagent-Token）
       ▼                                                          │
┌──────────────── pi（UPSTREAM 引脚 v1.7.0，独立二进制内嵌 Bun）────┴───────────────┐
│ Agent 内核：工具循环 / 会话 JSONL 树 / 压缩 / MCP（pi 直连 LLM 端点）               │
│ 内建工具全部关闭（settings defaultTools: []），仅暴露 bridge 注册的围栏化工具       │
│ └─ bridge/dist/index.js（pi 扩展，编译后 JS、零运行时依赖，jiti 加载）              │
│      1. 策略门：tool_call → POST /api/bridge/policy；宿主不可达即 fail-closed；     │
│         confirm 弹窗 2 分钟超时；非交互运行（PAGENT_INTERACTIVE=0）直接拒绝         │
│      2. project_trust：PAGENT_TRUST_AUTO=yes 自动应答，不阻塞 RPC                 │
│      3. 宿主工具：pagent_host_info · pagent_fs_* → /api/fs/*                      │
│                   pagent_search → /api/search · pagent_tos_* → /api/tos/get       │
└───────────────────────────────────────────────────────────────────────────────────┘

外部依赖：
  LLM 端点（OpenAI / Anthropic / Google 兼容）  ← pi 子进程直连（models.json；
                                                  apiKey 经 $PAGENT_MODEL_KEY_<i> 环境变量）
  Embeddings 端点（OpenAI 兼容，独立于聊天模型）← 宿主直连（embed.cfg.json）：
      云端服务，或本地模型栈（pagent-embed.service，仅回环 :18261）
  TOS Web API（默认 http://127.0.0.1:8181）    ← 宿主代理（RSA 登录 + 文件管理委托）
```

宿主与 pi 之间只有两条通道：宿主→pi 的 RPC stdio，pi→宿主的 loopback HTTP
（bridge 主动发起）。pi 不依赖系统 Node（独立二进制内嵌 Bun）。

## 组件

| 组件 | 形态 | 职责 |
|---|---|---|
| 宿主 `bin/pagent` | Go 1.26 静态二进制（CGO_ENABLED=0，web 经 go:embed） | HTTP API、鉴权与 CSRF、策略引擎、路径围栏、技能/会话/自动化管理、pi 子进程监管与空闲回收、事件中枢、语义索引、TOS 代理与委托 |
| pi 运行时 `pi/` | 上游引脚的独立二进制 + 附属资源（verbatim + sha256） | Agent 内核：工具循环、会话（JSONL 树）、压缩、MCP；直连 LLM 端点 |
| bridge `bridge/` | 编译后的零依赖 JS（pi 扩展，tsc 编译，jiti 加载） | 策略门、project_trust 应答、宿主工具（fs / 搜索 / TOS / host info）、回复语言注入 |
| web `web/` | Vue 3 + Vite SPA | 聊天（SSE 带序号流式渲染）、技能、文件库、自动化、设置、401 登录层 |
| 内置技能 `skills/builtin` | Agent Skills 目录（SKILL.md frontmatter） | 随包发布，只读层 |
| 本地模型栈 `scripts/local_embed.py` / `local_media.py` | systemd sidecar（pagent-embed.service，仅回环 :18261）+ ffmpeg/ffprobe | ONNX embeddings（BGE）适配器；媒体识别 worker（ASR/视觉 → OCR、物体标签、带时间戳转写） |

宿主侧 internal 模块：`agent`（RPC / 会话文件 / bridge token 注册表）、
`automation`、`config`、`embedcfg`、`library`（选中根 + tos.session.json）、
`modelcfg`、`nasfs`、`policy`、`search`（indexer / job / media / store）、
`server`（按域拆分的 API 文件 + auth.go 鉴权中间件）、`skills`、
`tosbridge`（登录 + fm 文件管理）、`version`。

## 进程模型

```
pagent serve（systemd，User=pagent，:18260，MemoryMax=1G）
  ├─ HTTP：SPA + /api/*（鉴权中间件包裹；/api/health 与登录端点放行）
  ├─ 每个对话一个子进程：pi --mode rpc -e bridge/dist/index.js
  │     --session-dir <SessionsDir> --model <默认模型>
  │     Env: PI_CODING_AGENT_DIR / PAGENT_HOST_URL / PAGENT_TRUST_AUTO=yes
  │          PAGENT_ROOT_DIR / PI_OFFLINE=1 / PAGENT_LOCALE_INSTRUCTION
  │          PAGENT_BRIDGE_TOKEN（每次 spawn 随机）/
  │          PAGENT_MODEL_KEY_<i>（provider API key）/
  │          PAGENT_INTERACTIVE=0（仅自动化/run-now 的非交互子进程）
  │     · 空闲回收：15 分钟无用户活动关闭（PAGENT_IDLE_REAP 分钟数，0 关闭）
  │     · 下次 prompt 自动 switch_session 回到回收时的会话
  │     · 打开页面（events/history/models）不拉起子进程
  ├─ automation scheduler（宿主内 goroutine，启动即跑 + 每分钟 tick）：
  │     due 任务 → Spawn 短命 pi（--no-session，非交互）→ PromptAndWait
  │     → 结果写回 automations.json
  └─ pagent-embed.service（可选 sidecar，仅回环 :18261）：
        local_embed.py（ONNX/BGE embeddings 适配器）
        + local_media.py（媒体识别 worker，ffmpeg + 本地 ASR/视觉模型）
```

pi 事件被宿主视为不透明 JSON：请求/响应关联在 internal/agent 完成，其余
事件进入宿主的事件中枢（带序号的环形缓冲，1000 条 / 1 MiB），再 verbatim
经 SSE 下发。RPC 超时 30s（bootstrap/get_state 往返）。

## 对话数据流

```
浏览器 ──POST /api/chat/prompt──► 宿主 ──stdin JSONL prompt──► pi ──► LLM 端点
浏览器 ◄──SSE /api/chat/events──── 宿主 ◄──stdout JSONL 事件── pi
        （id: <序号>，重连带 Last-Event-ID，宿主从环形缓冲补发缺口）
需要确认时：pi 扩展 UI 请求 ──► 宿主 SSE ──► 浏览器对话框（2 分钟超时）
            浏览器 ──POST /api/chat/ui-response──► 宿主 ──extension_ui_response──► pi
刷新页面：GET /api/chat/history ──► 有子进程问 pi；无子进程直读最新会话文件
            （并把该文件记为续接目标，首个 prompt 拉起后自动 switch_session）
```

事件中枢使 SSE 连接与会话解耦：无子进程时流处于等待模式（首个 prompt 拉起
后自动接入）；空闲回收/重启后流保持不断；未决确认对话框在任意新连接上重放。

策略门是独立的旁路：每次工具调用，bridge 先回调宿主裁决（带 X-Pagent-Token，
见下），裁决通过后 pi 才执行工具；工具对宿主能力的访问（fs/搜索/TOS）再走
loopback HTTP 回宿主对应 API，由围栏与白名单兜底。

## 策略引擎

每次工具调用：bridge `tool_call` 钩子 → POST /api/bridge/policy →
宿主按预设 + allow/deny 覆盖裁决：

- `allow`：放行
- `confirm`：pi 内对话框确认（有 UI 时，经 SSE + ui-response 往返，服务端
  2 分钟超时即拒）；无 UI 一律拒绝（fail-closed）；非交互运行（自动化、
  run-now，PAGENT_INTERACTIVE=0）一律拒绝并显式报错
- `deny`：拒绝并附原因

预设：`read-only`（仅放行明确的只读工具，禁用 shell）/ `balanced`（默认，
只读和允许清单免确认，其余逐次确认）/ `full`（除 deny 清单全放行）。
deny 清单在所有模式下优先；宿主不可达时阻止工具执行。运行中的覆盖
（Settings 写 policy.override.json）优先于 config.json。

桥接进程通过 PAGENT_HOST_URL 回调 Go 服务，默认本机 + 实际监听端口。
分离部署时设置为桥接进程可访问的可信 pagent 地址。系统查询由 Go 服务
转发到设置中的 TOS 地址，换地址需要重新输入密码。

### 鉴权与凭据

#### M0 真机勘察结论（2026-12-20，TOS 7.0.1536 实测，authz Phase C 依据）

平台身份与鉴权机制（全部经真机验证，探针 `cmd/m0probe`/`cmd/m0sockprobe` 一次性
用后删）：

- **会话 Cookie**：固定名 `TMSESSNAME`（HttpOnly）+ `X-Csrf-Token` +
  `tos_current_username`，~30 天有效期；平台 nginx（8181）把整个 Cookie 头
  **原样透传**给 socket 应用（/v2/proxy 与 portal 两类块均验证）。
- **登录 API**：`POST /v2/login` 两次（先取 `X-Rsa-Token` 头的 base64 PEM 公钥，
  再提交 RSA-PKCS1v15 加密密码）；CSRF 两步：首请求 403 发 `X-Csrf-Token` cookie，
  带头重试即 200。**登出 `PUT /v2/logout`**，旧 cookie 三处（login/state、
  desktop/init、twm_authentication）立即失效。
- **身份解析**：`GET /v2/desktop/init` → `data.tosuser`（用户名）+
  `data.user_role`（0=管理员，2=普通用户 default）。`/v2/login/state` 只有布尔。
- **应用授权（官方模型）**：管理员默认可开一切应用；普通用户按应用授权。
  判定端点 `GET /v2/app/check_access/<app_id>` → bool（带本人会话调用）。
  存储 = PostgreSQL `tos` 库 `app_access_user(app_id, username=<数字uid>, is_allow)`；
  授权 UI 在 控制面板→访问权限→应用程序，写 API `POST /app/access/set`
  （**不带 /v2 前缀**，载荷 `{app_id, list:{user:[{username:<uid>,is_allow}], group:[]}}`；
  未注册应用可先 SQL 建行，注册后走 UI）。普通用户对未授权应用：check_access=false、
  `twm_authentication` 401。
- **平台鉴权服务**：`twm_authentication`（127.0.0.1:5057），`GET /validate/<path>`
  + 请求头 `X-Original-AppId`/`X-Original-URI`，按调用者 Cookie 判定：200 通过 /
  401 + `X-Auth-Url`（`http://<host>:<port>:/tos/?id=<app>#/`）。
- **nginx 级门（AppAccessControl 模式）**：系统应用模板在
  `/etc/nginx/AppAccessControl/AppAccessControl-<App>.conf`（`auth_request
  /auth-<App>` → 5057/validate，`error_page 401 = @redirect_to_auth` → 302 登录页）。
  第三方应用可在**自己的 conf.d 文件里复刻**（已实测：自带 auth_request 内部位置 +
  唯一命名的 `@redirect_to_auth_<app>`，nginx -t 通过，语义 302/200 正确）——
  注意命名位置不能与 CloudSync 的 `@redirect_to_auth` 重名。
- **代理通道行为**：conf.d 先于 nginx-extend include，故应用自己的
  `location ~ ^/v2/proxy/<app_id>/(.*)` 正则可覆盖通用 `/v2/(.*)` 转发；
  socket 应用走 `proxy_pass http://unix:/var/api/<app>.sock:/$1`。
  SSE 实测首字节 3ms 流式无缓冲（`proxy_max_temp_file_size 0` +
  `proxy_read_timeout 600s` 下 30s 流无中断）；25MB 上传 / 20MB 下载无碍
  （`client_max_body_size` 按位置设，nginx 默认 1M）。
- **共享夹与文件接口**：可见共享 `GET /v2/folder/list`（普通用户只见被授权的）；
  ACL 回读 `GET /v2/folder/res/acl/user?path=<绝对路径>&type=share|folder` →
  `{user:[...],group:[...]}`；文件写 API（M3 写工具用）：
  `/fileManage/CreateFolder`、`/fileManage/folderRename`、`/fileManage/moveFiles`、
  `/fileManage/folder/del`、`/fileManage/delFolders`（均在 /v2 下）。
- **运维坑**：TOS 把 coreutils `install` 换成了自家安装器（postinst 用 cp）；
  nginx 以非 root 业务用户运行（VM 上为 twmtest），conf.d 可写、重载
  `nginx -s reload` 免 sudo；`sudo systemctl reload nginx` 反而要求交互 TTY。
- **应用注册**：应用中心/应用权限面板只列已注册应用（`@apps` 元数据）；
  仅 dpkg -i 而未注册不出现在 授权面板/启动台。iframe 模式打包（M1）即走正规注册。

#### M1 实施结论（2026-12-20，v0.3.0 已部署 VM 验收）

- **监听面**：用户流量走 `/var/api/pagent.sock`（HTTP-over-unix-socket，
  二进制启动时 `mkdir+chmod 0666`）；`127.0.0.1:18260` 仅回环且只暴露
  `authz.BridgeAllowed` 白名单端点 + health（其余 404）。`PAGENT_DEV_USER`
  仅回环可用，出厂 unit 不设置（validate.py 断言）。
- **sandbox 三个坑（全部实测踩过）**：① `/var/api` 在 TOS 上是**指向
  /tmp/api 的符号链接**——列进 `ReadWritePaths` 会让 mount namespace 直接
  失败（exit 226/NAMESPACE）；② `ProtectSystem=strict` 把 /tmp 也置只读，
  socket 建不起来（bind: read-only）→ 必须用真实路径 `-/tmp/api` 授权，
  `-` 容忍不存在；③ `PrivateTmp=false`（socket 要落在宿主 /tmp/api 才能
  被平台 nginx 解析；平台自家应用如 CloudSync 甚至完全无沙箱）。
- **nginx 门**：`nginx/pagent.conf` 自带 AppAccessControl 模式的
  auth_request（/auth-pagent → 5057/validate）+ 唯一命名
  `@redirect_to_auth_pagent`。**不要信任 X-Auth-Url**：twm_authentication
  发出的地址是 `http://<host>:<port>:/tos/`（畸形双冒号，Chromium
  ERR_INVALID_REDIRECT）——门里自建 302 `$scheme://$http_host/tos/?id=pagent#/`。
- **会话复用陷阱**：TOS 登录**复用同一个 TMSESSNAME 值**（登录只是服务端
  重新绑定用户）。twm_authentication 对该值有短暂负缓存 → 刚登录完几秒内
  打开应用可能被 302，属平台行为，等待即可（pagent 自身 Identify 缓存
  60s 正/15s 负，逻辑上不受影响，因为 cookie 值未变时服务端身份已重绑……
  实测负缓存来源是平台侧）。
- **验收矩阵（三账号）**：未登录 302 登录页/API 401；伪造与缺
  X-Csrf-Token 401；pagother（未授权）API 403；paguser（平台已授权、
  M1 仅管理员）API 403 + 前端「无权限」层（含用户名，§8.9 语义：停止
  渲染不回退登录）；管理员全通——页面加载、`/api/auth` 返回
  `{user:{name,role,admin}}`、身份卡显示 当前用户/角色、SSE 在线；
  TOS 登出即时 401/302；restart 后 socket 重建一切恢复。
- **删除面**：本地密码（PBKDF2/admin.json）、本地会话 cookie、登录限速、
  存储的 TOS 账号（tos.cfg.json/.hostkey/RSA 登录/AES 封装）全部移除；
  `/api/auth/login` `/api/auth/password` `/api/auth/logout` 端点删除；
  `GET /api/auth` 变身份探针。

#### M2 实施结论（2026-12-20，v0.3.1 已部署 VM 验收）

- **Tenant（internal/server/tenant.go）**：每 TOS 用户一套运行时，数据根
  `data/users/<name>/`（workspace、pi-home、sessions、skills、library.json、
  automations.json、tos.session.json、policy.override.json、search.db、
  embed.cfg.json），构建时懒加载（TenantFor/tenantOf），自带
  automation 调度器 + pi 空闲回收 + 断点续扫。租户 db 构建即
  `db.Migrate`（V2 job 表——否则 job handler 500 "no such table"）。
- **全局管理员资源**：模型 providers（PUT /api/models）、embedding 配置
  （PUT /api/embed——写全局 embed.cfg.json 并应用到所有租户 ix）、V2
  空间/注册表、媒体库、技能安装——`requireAdminHandler` 门禁；
  普通用户 PUT → 403「仅管理员可以修改全局设置」。
- **门禁翻转**：authenticate 接受 `admin || AppAccess`（平台
  `/v2/app/check_access/pagent` 判定，60s/15s 缓存）——已授权普通用户
  全面可用；未授权 403（前端「无权限」层）。
- **bridge token → owner**：`agent.NewBridgeToken(owner)` 注册表携带属主，
  /api/bridge/policy 按属主租户的策略引擎裁决；/api/policy、聊天事件、
  会话、资料库、自动化、ui-prefs 全部按租户隔离。
- **前端**：非管理员隐藏「模型管理」导航与技能安装卡（/api/auth 的
  `user.admin` 驱动）；身份卡显示 当前用户/角色。
- **验收（VM 三账号）**：twmtest 全功能 + 模型管理可见；paguser（已授权）
  在线可用、无 403、设置无模型管理入口、PUT models 403；pagother（未授权）
  403。租户目录 data/users/{paguser,twmtest} 隔离创建。
- **已知取舍**：全局 embedding 配置（管理员设置，租户构建时导入各自
  embed.cfg.json）；「先配置一个模型」按钮对未配置 NAS 的普通用户仍指向
  模型管理（管理员职责）——首次部署由管理员完成模型配置。

#### 当前鉴权（改造前，端口模式）

- 所有 /api/*（health、SPA 壳与登录端点除外）必须通过鉴权：TOS 会话
  Cookie 透传（经 /v2/login/state 校验，正 60s 负 15s 缓存）或本地管理
  口令（data/admin.json，PBKDF2-SHA256，POST /api/auth/login 发会话
  Cookie，登录限速）。
- CSRF：变更请求须带 X-Pagent-Client 头并同源（Origin / Sec-Fetch-Site）。
- bridge 回调须带每子进程随机 token（X-Pagent-Token，经环境变量注入，
  随会话销毁），且只覆盖 bridge 实际调用的端点前缀。
- pi 子进程禁用全部内建工具（settings defaultTools: []），只保留围栏内
  的 pagent_* 工具；技能两层目录（内置 + 已安装）写进 settings.json 并
  只读入围栏，供 pagent_fs_read 读取 SKILL.md。
- models.json 以 0600 存储，apiKey 用 $PAGENT_MODEL_KEY_<i> 环境变量
  引用（无 key 端点保留空字面值），密钥不落盘；TOS 口令以 data/.hostkey
  派生的 AES-256-GCM 密封存储（旧明文读取兼容、下次保存升级）；委托
  会话 tos.session.json 0600 + 12 小时 TTL，捕获/转发时剥离 pagent 自身
  Cookie。

## 文件访问围栏（nasfs）

- 托管 workdir：读写
- config.json 的 FS roots：ro / rw
- library 页选中的共享根：只读（并入围栏）
- 技能两层目录：只读（agent 通过 pagent_fs_read 读 SKILL.md）
- 其余路径一律拒绝；路径经符号链接解析后仍须在根内；Move 要求源与
  目标均可写；Search 带 ctx、文件数（4000）与字节（64 MiB）预算
- `pagent_fs_read` 支持 offset/limit 分页（每次 ≤1 MiB）
- bridge 的 pagent_fs_* 工具只是 /api/fs/* 的薄封装，围栏与策略引擎在
  宿主侧强制执行

## 模型与索引技术（AI library / 语义检索）

### 全链路

```
                     ┌──────────── 文件来源 ─────────────┐
                     │ 本地磁盘（os.ReadDir）· TOS 共享根  │
                     │ （委托会话 → fileManage 分页）       │
                     └────────────────┬──────────────────┘
                                      ▼ 手动选择目录（≤128 个，资料库根内）
┌──────────────────────────── 索引器（internal/search）────────────────────────────┐
│ 1. 发现：目录分页 2000/页 · 跳过 .git/node_modules/@eaDir 等 · 不跟符号链接      │
│    · ≥10000 项目的目录暂停等待 decision：skip / slow(1s/页) / continue           │
│ 2. 分类：按扩展名 → document / audio / video / image（未列出扩展名不索引）       │
│ 3. 增量：mtime + 模型指纹比对，未变且同模型则跳过（Skipped）                       │
│ 4. 抽取：document → 纯文本/PDF 文字层/OOXML+EPUB 文本                            │
│           media → 可选本地识别（ASR + OCR + 物体标签，见下）                      │
│ 5. 分块：按 rune 滑窗 480 字符 / 重叠 64，批 16 调 embeddings 端点               │
│ 6. 入库：SQLite（WAL · modernc 纯 Go），每文件一个事务原子替换                    │
└───────────────────────────────┬────────────────────────────────────────────────┘
                                ▼
┌───────────────────────── 存储（data/search.db）─────────────────────────┐
│ chunks(path, mtime, pos, text, vec float32 LE blob)                     │
│ files(path, name, kind, size, mtime)      ← 资料库清单 / 分页浏览        │
│ file_models(path, model)                  ← 模型指纹，换模型不混用       │
│ media_text(path, mtime, text)             ← 媒体识别原始转写             │
└───────────────────────────────┬─────────────────────────────────────────┘
                                ▼ 查询
┌──────────────────────── 混合检索（hybridIn）──────────────────────────┐
│ ① 正文精确子串（CJK 去标点归一化，≥4 汉字）   score = 0.95 + 0.05·cos   │
│ ② 文件名子串                                  score = 0.90            │
│ ③ 语义（暴力余弦，全量 chunks 扫描）           score = cos（有 query 时 ×0.89）│
│ → 每文件只留最佳段落，取 top-k（默认 12，≤50）                           │
│ → 无 embeddings 配置/失败时退化为 ①+②（关键词 + 文件名）                 │
└──────────────────────────────────────────────────────────────────────────┘
```

### Embedding 模型

| 模型 | 语言/维度 | 文件（同目录） | 体积 | 下载 |
|---|---|---|---|---|
| `bge-small-zh-v1.5` | 中文（512 维） | `model_quantized.onnx` + `tokenizer.json` | ≈24.4 MB | ModelScope 优先 → HuggingFace 兜底 |
| `bge-small-en-v1.5` | 英文（384 维） | 同上 | ≈34.7 MB | 同上 |
| `paraphrase-multilingual-MiniLM-L12-v2` | 多语言（384 维） | 同上 | ≈135.4 MB | 同上 |

- 本地推理：`pagent-embed.service`（systemd，DynamicUser，StateDirectory，
  仅 `127.0.0.1:18261`，MemoryMax=640M / CPUQuota=170% / Nice=10）。
  `scripts/local_embed.py` 是回环 OpenAI-compatible `/v1/embeddings` 与
  `/catalog` 适配器：ONNX Runtime CPU（intra_op 2 线程；MULTI 批量 1，其余
  批量 4）；tokenizer 截断 512；BGE 取 CLS、MULTI 取 mean pooling；输出
  L2 归一化。单请求 ≤16 条 / ≤256 KiB。
- 模型目录 `data/embed.cfg.json`（0600；base_url + model，可空 key）；
  模型指纹 = `sha256(base_url\0model)`，向量按指纹绑定，不同模型/端点
  的向量不混算（旧向量仍可做关键词检索）。
- 下载与安装：`/api/embed/local` → `scripts/embed_catalog.py`，ModelScope
  优先、HuggingFace 兜底；按 pinned 字节长度 + SHA-256 流式校验，临时目录
  原子改名；磁盘余量 < 模型大小 + 64 MiB 拒绝。已安装目录
  `/var/lib/pagent-embed/<model>/`（BGE-zh 兼容按当前目录查找）。

### 模型注册表（V2 Phase 1，internal/db + internal/model + internal/ai）

语义检索的模型管理正在升级为统一注册表（设计见
[architecture-v2.md](architecture-v2.md)，审计依据
[architecture-v2-audit.md](architecture-v2-audit.md)）。Phase 1 已落地：

- **Migration Runner**（internal/db）：启动时对 search.db 执行带版本与
  checksum 的增量迁移（schema_migrations 表）。Migration 001 建
  ai_models / ai_model_artifacts / ai_model_bindings 三表；全部为新增
  表，旧链路（chunks/files/file_models/media_text）不受影响。
- **Registry**（internal/model）：Manifest 解析与校验（model_id/能力/
  artifact sha256）、Repository 读写、绑定互斥默认（partial unique index）、
  **空间指纹** = sha256(artifact_hash|tokenizer_hash|revision|pooling|
  normalization|dimensions)。端点 URL 不参与指纹（与上面旧
  `sha256(base_url\0model)` 的语义差异是 V2 的核心修正点）；
  remote 模型落在 `remote:` 命名空间且初始 `unverified`。
- **AI Manager**（internal/ai）：capability → 默认模型 → Provider 路由
  入口；`SyncEmbeddingConfig` 在每次启动与设置保存（PUT /api/embed）时把
  embed.cfg.json 幂等导入注册表并注册 Provider；本地三个引脚模型常驻
  可切换（端点共用）。API key 仍只在 embed.cfg.json / 环境变量，
  注册表不存凭据（SEC-6）。
- **API**（全部经鉴权/CSRF 中间件，Q-2 测试齐备）：
  `GET /api/ai/models`（模型列表 + 安装探测 + 指纹 + 空间状态）、
  `GET /api/ai/capabilities`、`PUT /api/ai/capabilities/{name}`（切换默认）。
  安装探测只对回环端点生效（`GET :18261/catalog`），远程端点不探测。
- **兼容性**：检索链路仍走旧 `file_models` 指纹（不变）；绑定切换是
  元数据操作，在 Search V2（Phase 4）迁移向量之前不改变检索行为。

### 任务系统（V2 Phase 2，internal/jobs + search 集成）

耗时 AI 任务统一记录在 `ai_jobs` / `ai_job_items` / `ai_job_events`
（Migration 002，V2 §8.3；idempotency_key 的唯一索引由 Store 的
active 检查代替——同一选择的任务结束后允许再次提交）。

- **持久化语义**：一次 reindex = 一个 Job；发现阶段注册的待处理文件 =
  Item（进度只计 COMPLETED）。文件级成功/失败/跳过独立落盘，
  单文件失败不影响其余文件。
- **租约与恢复**：Job/Item 均带 `worker_id`+`lease_until`；运行中每分钟
  心跳续约（媒体抽取 45 分钟也安全）。进程重启后 `ResumeInterrupted`
  恢复过期租约的 reindex：沿用原 Job 身份续跑剩余 Item
  （mtime 比对使已完成文件的开销可忽略），不再从零开始。
- **取消/重试/暂停**：`Stop()` 同时取消内存任务与 Job 行；
  `/api/jobs/{id}/retry` 重置 FAILED/未完成 Item 后按原身份续跑；
  排队任务可暂停（PAUSED 不参与领取）。
- **Scheduler**（internal/jobs.Scheduler）：通用领取循环
  （优先级 P0>P2、租约、恢复、重试上限、panic 隔离），单元测试
  覆盖双 Worker 竞争/优先级/恢复/取消/重试全部验收点。Phase 2 只有
  reindex 一种任务类型且由索引器驱动；Phase 3 媒体任务接入后启用
  Scheduler 执行器注册。
- **API**（全部过鉴权/CSRF，Q-2 用例齐备）：`GET /api/jobs`、
  `GET /api/jobs/{id}`（含 items/events）、`POST /api/jobs`（type=
  document.reindex）、`POST /api/jobs/{id}/cancel|retry|pause|resume`。

### 权限层目标形态（internal/authz，待实施）

现状是四套机制分散：HTTP 认证（server/auth.go）、工具策略（internal/policy,
按工具名）、文件围栏（internal/nasfs）、TOS 委托会话（library+tosbridge）。
目标：收拢为独立权限包，统一决策模型 **Subject → Resource → Action →
Decision(Allow/Deny/Confirm+作用域)**：

```
internal/authz/
├── identity.go   # Subject 解析：TOS 用户 / 本地管理员 / agent(bridge token) / 匿名
├── session.go    # 本地会话存储 + TOS 会话校验缓存（从 server/auth.go 迁入）
├── csrf.go       # 写请求 CSRF 判定（迁入）
├── decision.go   # 统一决策入口；server 只保留薄 HTTP 中间件
├── policy.go     # 策略 v2：规则=(工具, 参数匹配器, 决策, 作用域:单次/会话/限时)（P1-8/F-6 落点）
├── fence.go      # 文件围栏作为 Resource 后端（nasfs 适配）
└── tos.go        # TOS 适配器：用户身份映射、共享权限回读（F-17 多用户地基）
```

实施顺序：A 抽取（auth.go 迁入，行为零变化）→ B 统一决策（policy+nasfs
接入同一 Decision 接口，即策略 v2）→ C TOS 深度适配（按 TOS 用户隔离
会话/资料库/围栏）。server 包保持传输层职责，业务 handler 不做鉴权判断。

### 策略 v2（authz Phase B，内部决策引擎）

P1-8 的落点（review §2.3 V2 约束之外的新增不变量见下）：

- **参数规则**：`policy.Rule{Tool, PathPrefix, CmdClass, Decision, Reason}`
  — 决策按 硬拒绝(deny 列表) → **作用域授权(grants)** → 参数规则 → 预设。
  硬拒绝永远优先（grant 不能复活 deny）；规则首匹配生效；`PathPrefix`
  必须绝对路径（POSIX `/Volume1/...` 或 Windows 盘符，跨构建宿主判定一致）。
- **命令分类**（authz.ClassifyCommand）：`read`（全是已知只读二进制且无重定向）/
  `write`（含 rm/mv/重定向/系统管理类）/ `exec`（未知或其它，fail-closed）。
  规则可写 `{tool:"bash", cmd_class:"read", decision:"allow"}`，
  于是 `ls` 无需确认而 `rm -rf` 仍走确认——同一工具不同命令类别。
- **作用域授权**（authz.Grants）：用户确认后可记录
  `{tool, path_prefix, cmd_class, scope: once|session|timed}` —
  一次/会话/限时；长前缀优先匹配；once 用后即焚；超时惰性清除。
  `POST/GET/DELETE /api/policy/grants`（鉴权/CSRF/Q-2 测试齐备）。
- **持久化**：规则随 policy.override.json 的 `policy_rules` 字段落盘，
  启动时 cmd/pagent 经 `SetPolicyRules` 注入；`PUT /api/policy` 校验
  （decision/cmd_class/绝对路径/≤128 条）后原子写入。
- **接线**：bridge 早已把 `input`（path/command）原样传给宿主，
  `handleBridgePolicy` 的 `Decide(tool, input)` 现在真正利用参数。
- **未做（后续）**：确认卡 UI 的「本会话允许/限时允许」按钮（目前
  grants 由 API 驱动）；nasfs 围栏接入同一 Decision 接口。

### 索引空间（V2 Phase 4，Search V2 多模型共存）

Migration 004 四表（ai_index_spaces / ai_index_bindings / chunk_embeddings /
file_index_state，V2 §8.5）。核心不变量见 review §2.3 V2-1/V2-2：

- **双写**：索引器写入旧表（chunks/file_models，兼容不变）的同时，把同
  一批向量以 (path,mtime,pos,space_id) 落到 chunk_embeddings，写入目标
  = 显式构建目标，否则 = 当前绑定的 active 空间。
- **读路由**：默认绑定是"新空间"→ 向量扫描走 chunk_embeddings（按
  space_id 隔离，跨空间永不混算）；绑定是 legacy 空间或无绑定 → 旧
  chunks+file_models 扫描，行为与 0.2.9 之前逐字节一致。
- **legacy 注册**：启动时把 file_models 里的旧指纹组注册为空间——本
  地引脚 ONNX 模型可确认产出 → status=legacy 并自动绑定；其余
  （远程端点等无法确认服务端版本）→ legacy_unverified，只读、永不绑
  定、不可删除。
- **原子切换**：构建（POST build）只写新空间、查询继续由绑定空间服
  务；完成后激活（POST activate）先过**覆盖门禁**（每个有文本向量的
  文件在新空间都有向量，行数对账），再在单事务里翻转默认绑定；回滚
  = 翻回旧空间。active 空间禁止删除。
- **API**（鉴权/CSRF 全覆盖）：`GET /api/search/spaces`、
  `POST /api/search/spaces`（按当前 embedding 配置建空间，同指纹幂等）、
  `POST .../{id}/build`（对当前资料库根重建）、`POST .../{id}/activate`、
  `DELETE .../{id}`。`/api/search` 行为不变（走默认绑定）。
- **4b 待做**：FTS5 trigram 关键词通道 + RRF 融合（OPT-1/2）、legacy
  向量批量复制进 chunk_embeddings（旧扫描路径无限期可用，不阻塞）。

### 媒体资产管理（V2 Phase 3，internal/media）

媒体识别结果除了转写文本（media_text，检索用），现在还落盘为结构化
标注（Migration 003 五表，V2 §8.4）：

- **worker 协议扩展**：宿主设置 `PAGENT_STRUCTURED=1` 后，worker 在最终
  文本数组前额外输出一个 `{"annotations":[...]}` 对象，保留 OCR 置信度、
  MobileNet top-3 概率、ASR 时间戳。旧宿主不设该变量、只读最终数组，
  协议向后兼容。调用链已收编到 `media.Extract`（staging/执行/解析）。
- **标注入库**（media.Store.Record）：`media_assets` 每媒体文件一行
  （asset_id=path 哈希，稳定可重放）；每任务一条**当前**标注
  （is_current=1 唯一，重识别自动归档旧版本为历史）；标注带
  model_id + model_fingerprint（worker 目录模型文件的 sha256，进程内缓存）。
- **标签隔离（V2 §6.4 硬要求）**：`media_asset_tags.source` 区分
  `user` / `model`。模型标注只写 model 行（source_key=模型 id）；
  `PUT /api/media/assets/{id}/tags` 只替换 user 行。重复识别、换模型
  重跑都不会覆盖用户标签。
- **独立重试**：`media.analyze` 是第二种 Job 类型（media.Analyzer
  执行器：单 Item=单文件，失败精确落到该 Item）。上传钩子把新上传的
  图片/音频/视频直接入队（上传立即返回，V2 §6.2）。通用 Scheduler
  在此阶段启用，ClaimTypes 白名单保证不会抢占索引器自管的 reindex。
- **API**（鉴权/CSRF 全覆盖，Q-2 用例齐）：`GET /api/media/assets`、
  `GET /api/media/assets/{id}`（当前标注）、`.../annotations`、
  `.../tags`、`PUT .../tags`（仅 user 行）。
- **CLIP**：Provider 接口（ai.ImageEmbeddingProvider）与 media_embeddings
  表已就位（space_id 隔离，图文必须同指纹空间）；模型部署与编码链路
  属 Phase 3.5，本阶段不引入新模型下载。

### 媒体识别流水线（local_media.py，每文件一个 worker 子进程）

```
媒体文件（已入资料库） ─► 暂存私有临时副本（≤1 GiB，大小校验）
   ├─ image ─► 单帧：OCR（置信 ≥0.55）+ MobileNetV2 标签
   ├─ video ─► ffmpeg 均匀抽帧（≤24 帧，间隔 ≥30s；<30s 取中间帧；缩放 ≤1280px）
   │            ├─ OCR 去重 ────► [mm:ss 文字] …（单段 ≤6000 字）
   │            └─ 标签 top-3（概率 ≥12%）► [mm:ss 画面推测] …
   └─ 音轨 ──► ffmpeg 16kHz 单声道，25 秒分段（静音阈值 0.005 跳过）
                └─ SenseVoice（sherpa-onnx，int8，auto 语言，ITN）
                     ──► [mm:ss 语音] …
最终文本（换行拼接）→ chunkText → 嵌入 → chunks + media_text
```

- 模型清单（`/api/search/status` 的 `media_models`，按文件存在且非空判定
  installed）：`SenseVoice INT8`（`model.int8.onnx` + `tokens.txt`，语音）、
  `PP-OCRv6 Small`（`ocr/det.onnx`、`ocr/rec.onnx`、`ocr/keys.txt`，图片/帧
  文字）、`PP-OCRv4`（rapidocr_onnxruntime 内置备用）、`MobileNet V2`
  （`mobilenet.onnx` + `labels.txt`，物体标签）。
- 约束：单文件 ≤1 GiB，45 分钟超时；音频 ≤6 小时，视频 ≤1 小时；ffmpeg
  仅白名单协议（`file`）与格式；`PAGENT_MEDIA_LOW_CPU=1` 单线程 + nice 10。
- 媒体默认只按文件名索引；开启本地媒体识别（需先安装列表中的模型且
  embeddings 指向本地 `:18261`）才会产出上述带时间戳文本。空转写仍保留
  文件名索引。原始转写存 `media_text`，经 `/api/library/media` 取回全文；
  标签与转写为模型估计（bridge 系统提示要求模型如实声明）。
- 模型文件 `/opt/pagent-media/`（目录含检测逻辑 `media.go` 的
  `mediaAvailable` 与 `modelInventory`）；`/opt/pagent-embed/runtime` 为
  Python 3.10 + onnxruntime/numpy/tokenizers 运行时。

### 抽取限制与参数（编译期常量，TODO(settings) 计划进设置页）

| 项 | 值 |
|---|---|
| 纯文本文档 | 文件 ≤16 MiB 才扫描，嵌入前 1 MiB |
| PDF | ≤64 MiB，取文字层（扫描版 PDF 无文字层 → 仅清单；可走媒体 OCR 路径） |
| OOXML（docx/pptx/xlsx）+ EPUB | 容器 ≤64 MiB，抽取文本 ≤2 MiB（zip part 白名单 + `xmlText` 去标签） |
| 分块 | 480 runes / 重叠 64，按 rune 边界切 |
| 嵌入批 | 16 条/批 |
| 目录分页 | 2000 项/页；TOS 翻页间隔 100ms，slow 模式 1s；大目录阈值 10000 项；递归深度 ≤64 |
| 清单 | `files` 表按 kind / 名称子串 / 根过滤，mtime 降序分页（Web 100/页）；`indexedFile` 判定 chunk 存在且 mtime 一致 |

### 任务控制与 API

| 端点 | 作用 |
|---|---|
| `POST /api/search/reindex` | 开始索引：`{paths[1..128], media, low_cpu, refresh_media}`；路径须在资料库根内，不能同时选父/子目录；一次只跑一个任务 |
| `POST /api/search/stop` | 停止（取消 ctx，保留已写入；只清空本次选中路径内消失的文件） |
| `POST /api/search/decision` | 大目录（≥10000 项）询问应答：`skip` / `slow` / `continue` |
| `GET /api/search?q=&limit=&root=&kind=` | 混合检索（limit 默认 12，≤50） |
| `GET /api/search/status` | files/chunks/running/last_error/roots/kinds/progress/media_ready/model_configured/media_models |
| `GET /api/library` · `/api/library/folders` · `/api/library/media` | 浏览清单（分页/计数）、目录选择器（只列子目录）、媒体转写全文 |
| `GET/PUT /api/embed` · `GET/POST /api/embed/local` | embeddings 配置；本地模型目录/下载 |
| bridge `pagent_search` | → `/api/search?q=&limit=`，返回 JSON 行 `{id,path,passage,match,excerpt}`（最多 50） |

- 索引不随宿主启动自动运行（`main.go` 不再 `ix.Start`）；参数变更/换模型
  只保存配置并停止当前任务，不自动重扫。
- 增量语义：同路径再次触发时，mtime 未变且 `file_models` 为当前模型指纹
  的文件计 Skipped；`refresh_media` 强制重跑非 document 媒体。
- 状态机：`discovering → indexing → complete/stopped/failed`，大目录暂停
  `waiting`，停止中 `stopping`。

### 实测与已知取舍（docs/rag-31.md / 设备记录）

- 31 上约 1000 块：隔离题库首条正确 4/4；真实文档唯一短语 10/10、中位
  41ms。TestAI 120 个文件：首次全量 → 停止再启跳过 111、零失败；媒体
  抽样命中（中文语义、OCR、语音、画面标签）；标签/扫描件乱码属模型误差。
- 取舍：暴力余弦全表扫描（无向量扩展、CGO=0）；无自动定时/文件监听索引；
  未对扫描版 PDF 做版面级 OCR（走图片/帧 OCR 或仅清单）；换 embedding
  模型后需手动重扫旧文件；片段按字符分块，段落号不代表 PDF 页码。

## 自动化

任务持久化为 automations.json（name/interval_m/prompt/enabled）。调度器
随宿主启动、每分钟 tick；执行时以当前默认模型另起短命 pi 子进程，
`--no-session` 且不落会话文件，非交互（confirm 一律拒绝），最终助手回复
作为运行结果存回任务。

## TOS 集成

tosbridge 移植已验证的 TOS web API 登录流程：预热 cookie → 取
X-Rsa-Token → RSA 加密密码 → 登录 → 携带轮换 CSRF token 请求。宿主持有
连接配置与凭据；`POST /api/tos/get` 是路径白名单的只读代理（bridge 的
pagent_tos_apps / pagent_tos_storage / pagent_tos_desktop 都经由它），
换 TOS 地址需重新输入密码。

**文件管理委托访问（fm.go）**：共享卷由 TOS 平台管理时，服务账号可能
没有文件系统权限。委托回退在本地围栏拒绝（权限/不存在）时触发：
- `/api/fs/read`、`/api/fs/download`：路径须已入索引（文件级门槛）
- `/api/fs/list`：路径须在资料库根内（目录级门槛）
均走 TOS 文件管理 API（FMPage 分页 / FMReadContext 读取），凭据按优先级
取：请求转发的浏览器 Cookie → 设置的 TOS 账号 → tos.session.json（打开
文件页时捕获的浏览器会话，0600，12 小时过期）。后台索引扫描同样以用户
身份进行，避免给服务账号开文件系统授权。

## 会话管理

- 会话由 pi 持久化为 JSONL 树；宿主扫描首条用户消息提取标题（按 rune
  截断），列表按 (size, mtime) 缓存，侧栏不重扫未变文件。
- 当前会话切走/改名走 pi RPC（switch_session / set_session_name）；非
  当前会话改名直接向其 JSONL 追加链到当前叶子的 `session_info` 条目，
  不切换活跃子进程。
- 会话路径参数（切换/删除/改名）统一限制在 sessions 目录内的 .jsonl。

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
                                    ui.json / tos.session.json / embed.cfg.json /
                                    admin.json / .hostkey …）
```

systemd 单元遵循 TOS 约束：专用用户、NoNewPrivileges、ProtectSystem=strict、
ReadWritePaths 仅状态目录；省略 Restart=/Requires=；MemoryDenyWriteExecute
必须保持 false（Bun 运行时需要 JIT）；MemoryMax=1G（低配 ARM 兜底）。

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
