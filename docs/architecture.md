# pagent 架构

## 组件

| 组件 | 形态 | 职责 |
|---|---|---|
| 宿主 `bin/pagent` | Go 1.24 静态二进制（CGO=0，web 经 go:embed） | HTTP API、策略引擎、技能/会话/自动化管理、pi 子进程监管 |
| pi 运行时 `pi/` | 上游引脚的独立二进制 + 附属资源（verbatim） | Agent 内核：工具循环、会话（JSONL 树）、压缩、MCP |
| bridge `bridge/` | 编译后的无依赖 JS（pi 扩展） | 策略门、project_trust 应答、宿主工具暴露 |
| web `web/` | Vue 3 + Vite SPA | 聊天、技能、策略、自动化 UI |
| 内置技能 `skills/` | Agent Skills 目录 | 随包发布，只读 |

## 进程模型

```
pagent serve (systemd, User=pagent, :18260)
  ├─ HTTP: SPA + /api/*
  ├─ per conversation: pi --mode rpc -e bridge/index.js  (stdio JSONL 子进程)
  │     空闲回收；Env: PAGENT_HOST_URL / PAGENT_ROOT_DIR / PAGENT_TRUST_AUTO
  └─ (M3+) automation worker / TOS bridge client
```

pi 不预装 Node（独立二进制内嵌 Bun）；宿主与 pi 之间只有两条通道：
宿主→pi 的 RPC stdio，pi→宿主的 loopback HTTP（bridge 发起）。

## 策略引擎

每次工具调用：bridge `tool_call` 钩子 → POST /api/bridge/policy →
宿主按预设 + allow/deny 覆盖裁决：

- `allow`：放行
- `confirm`：pi 内对话框确认（有 UI 时）；无 UI 一律拒绝（fail-closed）
- `deny`：拒绝并附原因

预设：`read-only`（仅放行明确的读取工具，禁用 shell）/ `balanced`（默认，读取和允许清单免确认，其余逐次确认）/ `full`
（除 deny 清单全放行）。拒绝清单在所有模式下优先。宿主不可达时阻止工具执行。

桥接进程通过 PAGENT_HOST_URL 回调 Go 服务，默认使用本机和实际监听端口。分离部署时设置为桥接进程可访问的可信 PAgent 地址。系统查询由 Go 服务转发到设置中的 TOS 地址，换地址需要重新输入密码。

## 打包布局（deb）

```
/usr/local/pagent/bin/pagent        Go 宿主
/usr/local/pagent/pi/…              pi 运行时（verbatim + sha256 引脚）
/usr/local/pagent/bridge/…          编译后的扩展
/usr/local/pagent/{config.ini,pagent.lang,pagent.env,images/,init.d/,packaging-extras/}
/etc/pagent/config.json             首装种子（postinst，640）
/usr/local/pagent/data                     状态目录（sessions、已装技能、pi-home）
```

systemd 单元遵循 TOS 约束：专用用户、NoNewPrivileges、ProtectSystem=strict、
ReadWritePaths 仅状态目录；省略 Restart=/Requires=；MemoryDenyWriteExecute
必须保持 false（Bun 运行时需要 JIT）。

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
