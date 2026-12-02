# pagent 规划（v1，2026-12-02）

> 对标 TerraMaster 官方应用 Terai 的"AI 助手 + 管 NAS"，以开源 Agent 运行时
> pi（earendil-works/pi，MIT）为底座，按 tos-app-build-guide 手册流水线打包
> 上架 TOS App Center。第三方应用身份，**原创实现**——不引用 TerraMaster
> 专有代码或技能包。

## 一、事实基础（2026-12-02 核实）

| 项 | 事实 | 影响 |
|---|---|---|
| pi 发行 | v1.7.0（2026-11-27）自带 linux-x64 / linux-arm64 独立二进制（~59MB tar 内含 123MB 二进制 + docs/theme/wasm），内嵌 Bun，无 musl 版 | 免 Node，按 UPSTREAM 引脚 |
| pi 在 TOS 上 | ✅ M0 已验证：x64 二进制在 TOS 设备（Ubuntu 22.04 / glibc 2.35）正常运行 | 最大架构风险解除 |
| pi 权限 | 无内置权限系统；扩展 `tool_call` 钩子可 block/mutate | 治理由 pagent 宿主承担 |
| pi 技能 | Agent Skills 规范（SKILL.md）；Pi Packages 支持 npm/git/本地路径（离线可用） | 技能生态互通 |
| pi 集成 | SDK（进程内）/ RPC（stdio JSONL）/ JSON（一次性）；RPC 支持 fork/clone/steer/abort/扩展 UI 请求 | 选 RPC |
| pi 信任 | `project_trust` 事件可编程应答（trusted: yes/no/undecided） | RPC 模式不会被信任提示卡住 |
| pi 缺失 | 子代理、计划模式不内置；MCP 内置 | 可选增强 |
| Terai | 官方应用：root 运行、nginx 内嵌、TOS 会话鉴权、技能源自 OpenClaw 导入、最低 8GB、仅 x86_64 | 特权不可得；低配 ARM 是差异化空间 |
| 设备 | 66 = x86_64 Ubuntu 22.04 glibc 2.35 16GB（验收机）；ARM 机待寻 | 双架构验收 |
| TOS 第三方 | 专用系统用户 + open_path 端口模式；共享目录 755 root:root（专用用户默认可读） | 写入需授权设计 |

## 二、定位

**比 Terai 好的六件事**：

| 维度 | Terai | pagent |
|---|---|---|
| 模型 | 仅 Anthropic + OpenAI 协议 | pi 1.7：OpenAI/Anthropic/Google + 任意 OpenAI 兼容端点（DeepSeek/Qwen/GLM/Ollama…） |
| 技能 | 9 个内置封闭技能 | 开放平台：内置/上传/git·npm/技能目录/AI 对话式创建 |
| 权限 | 规则藏在二进制 | 策略页可见可改、逐次确认、审计可导出 |
| 身份 | root 运行 | 最小权限专用用户；TOS 操作需用户显式授权 |
| 自动化 | 无 | 定时任务、目录监听、通知 |
| 入口 | 仅 Web | Web + SSH TUI（pi 原生）+ 无头 CLI |
| 硬件 | 最低 8GB，仅 x86_64 | 对话不设 8GB 门槛，双架构 |

## 三、架构（已定型并落地骨架）

```
浏览器(SPA) ──HTTP──▶ pina 宿主 (Go, :18260)        ← 常驻 ~10MB(静态二进制)
                       ├─ API: /api/health|version|bridge/policy
                       ├─ 策略引擎 (read-only|balanced|full + allow/deny 覆盖)
                       ├─ (M2+) 会话/技能/自动化/模型管理/TOS Bridge/审计
                       └─ 按会话拉起 pi 子进程 (RPC stdio JSONL)
                              └─ bridge 扩展: tool_call→宿主裁决; NAS 工具→宿主
```

- **宿主 Go + pi 独立二进制**：deb 免 Node；pi 子进程按会话启停省内存；
  凭据只在宿主，pi 侧无密钥。
- **bridge 编译为无依赖 JS**：pi 用 jiti 加载；类型导入被 tsc 擦除，运行时
  零 bare import（已验证）。
- **备选（弃）**：TS 宿主 + 内置 Node 22 + SDK 进程内——多背运行时、无隔离。

## 四、技能体系

格式 = Agent Skills 规范（与 Claude Code / Codex / OpenClaw 互通）。

| 层 | 位置 | 说明 |
|---|---|---|
| 内置 | `/usr/local/pagent/resources/skills/` | 随版本发布，只读 |
| 已安装 | `/var/lib/pagent/skills/<name>/` | 用户添加，同名覆盖内置 |
| 技能目录 | `pina-skills` 仓 index.json（带 sha256） | 一键安装/更新 |

**新增四途径**：AI 对话式创建向导 / 上传 zip·NAS 文件夹（安装前校验）/
git·npm（Pi Packages）/ 技能目录。

**权限清单**：`pina-skill.yaml` 声明能力（读写、bash、HTTP 主机、TOS API），
安装时像手机权限一样展示，策略引擎运行时强制；带脚本技能需明确批准。

首批内置：文件整理/查重/改名/空间分析/文档摘要；TOS 问答指引（依公开帮助
文档自写，不抄专有包）；skill-creator / automation-creator / rclone-sync。

## 五、安全与治理

- 策略引擎：allow / confirm / deny；预设 read-only（默认 balanced）/ full，
  外加工具名 allow/deny 覆盖（已实现 v1）。
- 确认卡：浏览器显示命令原文与风险说明，超时即拒；无 UI fail-closed（已实现）。
- 审计：逐次记录 + 脱敏（Bearer/Cookie/key/SK 前缀，借鉴 Terai 的 redact 思路）。
- TOS Bridge：用户显式授权凭据（`tnas_api.py` 的 RSA 登录流程作参考），
  默认只读，实验特性默认关闭。

## 六、里程碑（首版范围已确认：四块全做）

| 阶段 | 内容 | 状态 |
|---|---|---|
| M0 技术验证 | x64 运行 ✅、bridge 加载 ✅、RPC 信任 ✅、内存（宿主 7.3MB/pi 96.5MB）✅、deb 生命周期 ✅、LAN 可达 ✅；余 arm64 机型 | 6/7 ✅ |
| M1 打包骨架 | build.sh 双架构 + unpack_check + CI（设备实测部署通过） | ✅ |
| M2 核心助手 | RPC 会话编排（对话/分叉/历史）、模型管理、策略 v1（已就绪）、技能上传+AI 创建、Web 认证 | |
| M3 管 NAS | TOS Bridge、TOS 技能、自动化、通知 | |
| M4 技能生态 | 技能目录、git/npm、MCP 开关 | |
| M5 AI 搜索 | 可选插件：SQLite 混合检索（4GB 可用） | |
| M6 上架 | 26 语言、ARM 验收、截图、Release、tdp_submit 提审 | |

## 七、风险与对策

| 风险 | 对策 |
|---|---|
| pi arm64 在 TOS glibc 跑不了 | M0 待测；兜底内置 Node 22 + npm 版 pi |
| 独立二进制加载外部扩展失败 | M0 待测；兜底 Pi Package 随包分发 |
| GitHub Release CDN 直连不稳，gh/curl 失败会留下**半截文件**（已实测：26.9MB/58.9MB） | fetch_upstream.sh 的 sha256 闸门是唯一防线——verified 标记只在哈希精确匹配后写入，严禁手工放置；构建失败先删缓存重下 |
| Windows 开发机：Store `python3` stub 存在但不可用（exit 49） | build.sh 探测可用的 python（python3 → python 逐个试跑 `import json`） |
| TOS Web API 无公开文档 | 适配器 + 契约测试；实验特性默认关闭 |
| pi 迭代快 | UPSTREAM 固定版本 + 季度升级 + 冒烟（scripts/bump_pi.sh） |
| 低配 ARM 内存 | 空闲回收子进程 + systemd MemoryMax |
| 平台规则变化 | validate.py 固化全部官方规则，构建即检查 |

## 八、已确认的决定

- 项目名/App ID：**pagent**（平台查重通过后再注册）
- 架构：Go 宿主 + pi 独立二进制（RPC）
- 首版范围：对话+技能+文件只读、TOS 操作、自动化、AI 搜索
- 仓库：ericbyz/pagent，Public
- 本地路径：`D:\work\tools\pagent`
- 端口：18260
