# architecture-v2-audit（Phase 0 审计交付物）

> 审计对象：`main @ aa5d69b`（= 31 设备部署的 `0.2.8-office`）。
> 方法：本地源码审读 + 31 设备实测（DDL、:18261 catalog、服务状态）。
> 日期：2026-12-18。基线：`go test ./...` 10/10 包绿。
> 关联：[database-current-schema.md](database-current-schema.md)、
> [migration-plan.md](migration-plan.md)、[review-2026-12-17.md](review-2026-12-17.md)。

## 1. 模块清单与规模

| 包 | 行数(非测试) | 职责 | V2 关联 |
|---|---|---|---|
| internal/server | ~2000 | HTTP API(57 路由)、鉴权、SSE | 保留，新增 v2 API |
| internal/agent | ~1900 | pi RPC 子进程、会话、事件环 | 保留（规范：不重写 Pi） |
| internal/search | ~1700 | 索引器+Store+媒体提取 | **核心改造对象** |
| internal/nasfs | ~900 | 围栏文件系统 | 保留 |
| internal/tosbridge | ~500 | TOS API 客户端/委托会话 | 保留 |
| internal/policy | ~400 | 工具裁决 | 保留（v2 授权后续做） |
| internal/automation | ~300 | 定时任务 | 保留 |
| internal/skills | ~260 | 技能安装 | 保留 |
| internal/config | ~200 | data 目录布局 | 扩展 |
| internal/modelcfg | ~230 | 聊天模型配置 | **并入 Model Registry** |
| internal/embedcfg | ~60 | embedding 端点配置 | **并入 Model Registry** |
| internal/library | ~150 | 资料库根+委托会话 | 并入 Media Manager |
| bridge/ (TS) | — | pi 工具桥 | 保留 |

依赖方向（无环）：server → agent/search/nasfs/policy/library/tosbridge/skills/automation/config；
search → embedcfg/tosbridge；library → tosbridge；agent → bridge(外部进程)。

## 2. 现有 AI 调用链（改造前基线）

```text
业务/HTTP
  ├─ 聊天: server → agent.Manager → pi 子进程(RPC stdio) → DeepSeek 等(模型key在宿主注入)
  ├─ Embedding: search.Embed() → HTTP POST {embedcfg.BaseURL}/embeddings (OpenAI 兼容)
  │     31 实际指向 http://127.0.0.1:18261/v1 (local_embed.py)
  └─ 媒体: search.extractMedia() → 子进程 /opt/pagent-media/local_media.py (stdin/stdout JSON)
        gate: embedcfg.BaseURL 必须 == http://127.0.0.1:18261/v1 且 ffmpeg/ffprobe 存在
```

## 3. :18261 服务（实测 31 设备）

`local_embed.py`（DynamicUser, MemoryMax=640M, Nice=10, CPUQuota=170%）：

| 端点 | 行为 |
|---|---|
| GET /catalog | 3 个引脚模型 + 安装状态 + 下载 job |
| POST /catalog | 启动下载（ModelScope→HF 双源，sha256 校验，202/409/400） |
| POST /v1/embeddings | ≤16 条文本，≤256KiB；batch=1(MULTI)/4；CLS 或 mean pooling；L2 归一 |

特性：单模型常驻（换模型先卸载）；HTTPServer 串行推理；ORT CPU 2 线程、
禁 arena、禁 spinning；truncation 512。
引脚模型（sha256 已固化在 embed_catalog.py）：
`bge-small-zh-v1.5`、`bge-small-en-v1.5`、`paraphrase-multilingual-MiniLM-L12-v2`。
设备实测：3 个模型全部 installed。

## 4. 媒体 worker（/opt/pagent-media，实测存在）

`local_media.py`：单文件进程，stdin/stdout JSON + 进度行。
- ASR：sherpa-onnx SenseVoice（model.int8.onnx + tokens.txt），25s 分段，静音跳过
- 视觉：ffmpeg 抽帧 → MobileNet 分类（mobilenet.onnx）+ OCR（/ocr 目录）
- ffmpeg 协议/格式白名单，1 GiB 上限，45 分钟超时，PAGENT_MEDIA_LOW_CPU=1 降速

## 5. 任务系统现状（V2 Job Scheduler 的对照基线）

`internal/search/job.go` + `indexer.go`：
- **单任务串行**：一次只有一个索引/媒体任务（progress 结构 + mu）；
- **无持久化**：任务状态全内存，进程重启即失（无 ai_jobs 表）；
- 有取消（Stop→ctx）、有低速模式（lowCPU→PAGENT_MEDIA_LOW_CPU）、
  有决策暂停（Decide/ask，交互确认）；
- 增量靠 KnownMtimes 比对；委托 TOS 会话读取共享目录。
→ 满足 V2 §5.4 的"低速/取消/超时"雏形，缺：持久化、租约、Item 级断点、优先级、并发限制。

## 6. 模型管理现状（V2 Model Registry 的对照基线）

| 现状 | 位置 | V2 缺口 |
|---|---|---|
| 聊天模型 = models.cfg.json providers 数组 | modelcfg | 无 Manifest/版本/能力/指纹 |
| Embedding 模型 = embed.cfg.json 单条 | embedcfg | 同上；**指纹混入 baseURL**（storeFor），换端点=整库失效 |
| 本地 ONNX 引脚表 = embed_catalog.py（Python 内） | :18261 | Go 侧无感知；安装/校验只在 Python |
| file_models.model = sha256(baseURL\0model) | store.go | 非模型内容指纹；量化/预处理版本未参与 |

## 7. 可直接复用 / 必须改造清单

**直接复用（不重写）**：agent、nasfs、policy、tosbridge、skills、automation、
server(鉴权/CSRF/会话)、bridge、local_embed.py、local_media.py、embed_catalog.py。

**适配层改造**：
1. `search.Embed()` → 改走 AI Manager（Provider 接口），保留旧函数签名做兼容。
2. `storeFor` 指纹 → 换成 V2 §4.1 空间指纹；file_models 旧值识别为 legacy space。
3. `extractMedia` gate → 改由 AI Manager 判定本地推理可用性，去掉对
   embedcfg.BaseURL 的字符串耦合。
4. `modelcfg/embedcfg` → 成为 Registry 的两个导入源（一次性迁移，双读兼容）。

**新增**：ai/(manager/registry/router/lifecycle)、model/、jobs/、media/、search/space、
数据库 Migration 001–005 + Migration Runner。

## 8. 约束继承（来自 review-2026-12-17 §2，实施 V2 时全部适用）

- PL-3 静态 Go + go:embed；PL-5 端口 18260/18261 固定；
- PL-6 systemd 加固单元；PL-7 可写状态只在 data 目录；
- SEC-1/2/3 新增 API 自动纳入鉴权/CSRF（auth.go 中间件已按路由统一）；
- SEC-6 API key 不落 SQLite 明文（Registry 的 config_json 字段禁存凭据）；
- Q-4 后台任务可取消/超时/限并发；
- Q-2 新增 API 必须带"未鉴权被拒 + 越界被拒"测试。

## 9. 审计结论

1. V2 的五个模块（M01–M05）在现有代码中都有**雏形或部分实现**，
   改造是"收敛+补全"，不是推倒：Embedding 调用已统一为 OpenAI 兼容 HTTP，
   任务系统已有取消/低速/进度，指纹已有雏形（但语义错误）。
2. 最大风险点 = 指纹语义（§6）与 SQLite 迁移（见 migration-plan.md），
   两者都在 Phase 1/4 解决，不影响先建 Registry。
3. :18261 的引脚/sha256 机制已满足 V2 对 Artifact 校验的要求，
   Registry 第一阶段把 embed_catalog 的引脚信息**声明**进 Go 侧即可，
   不必改 Python。
