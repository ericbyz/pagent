# pagent

基于 [pi](https://github.com/earendil-works/pi)（MIT）Agent 运行时的 TOS 7
NAS 自托管 AI 助手。流式对话（OpenAI / Anthropic / Google 兼容端点，云端或
本地皆可）、开放的技能体系（内置 / 上传 / git·npm 安装）、透明可控的工具
权限策略、逐次确认的文件访问。自带 pi 独立二进制与静态 Go 宿主，**不依赖
系统 Node.js**，x86_64 与 aarch64 双架构。

> 状态：骨架阶段（v0.1.0）。规划见 [docs/plan.md](docs/plan.md)，
> 架构见 [docs/architecture.md](docs/architecture.md)。

Self-hosted NAS AI assistant for TOS 7, built on the pi agent runtime.
Streaming chat, an open skill system, a visible tool-permission policy and
confirmed file access. Ships a pinned pi binary plus a static Go host —
no system Node.js required, dual architecture. See [docs/plan.md](docs/plan.md)
for the roadmap (English-friendly structure, Chinese narrative).

## 布局

```
cmd/pagent/          Go 宿主入口（serve / version）
internal/            config / server / policy / version
web/                 Vue 3 + Vite 前端（构建产物 go:embed 进宿主）
bridge/              pi 扩展（策略门 / project_trust / 宿主工具）
skills/              内置技能（Agent Skills 规范）
scripts/             build.sh、pack_deb.py、unpack_check.py、validate.py 等
DEBIAN/ init.d/ images/ packaging-extras/   TOS deb 打包文件
UPSTREAM             pi 上游引脚（版本 + 双架构 sha256）
```

## 开发

```bash
# 宿主（需要 Go 1.24+；Windows/Linux/macOS 皆可）
go test ./...
PAGENT_PORT=18290 go run ./cmd/pagent serve

# 前端（Node 20+，产物由宿主嵌入）
cd web && npm ci && npm run build

# bridge 扩展类型检查
cd bridge && npm ci && npm run typecheck
```

## 打包与发布

```bash
./scripts/validate.py     # 元数据检查（config.ini / lang / 端口 / 单元）
./build.sh                # 双架构 deb 到 build/output/ + sha256 + 自检
```

发布遵循 `tos-app-build-guide` 手册：GitHub Release 附双架构 deb，开发者
平台从 Release 拉取。CI 见 `.github/workflows/`。

## License

MIT（见 LICENSE）。内嵌的 pi 运行时为 MIT，出处与引脚见 NOTICE 与 UPSTREAM。
与 pi 上游、TerraMaster 无隶属关系。
