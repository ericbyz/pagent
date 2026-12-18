# architecture-v2（Phase 0 审计交付物）

> Pagent AI 基础架构 V2 的落地架构。依据 V2 规范（writing-block）+ 审计实测
> （[architecture-v2-audit.md](architecture-v2-audit.md)、[database-current-schema.md](database-current-schema.md)、
> [migration-plan.md](migration-plan.md)）裁剪形成。2026-12-18。

## 1. 目标不变量（来自 V2 §14 + 本项目 PL/SEC 约束的交集）

1. 模型管理统一化：新增模型不改业务模块。
2. 推理调用统一化：业务层经 AI Manager，不关心模型在哪个进程。
3. 任务持久化：所有耗时任务可恢复/取消/重试。
4. 媒体资产统一结构（图片/音频/视频）。
5. 索引空间独立：多模型共存、向量不混用。
6. CPU 完整可用，GPU 仅接口预留。
7. 旧功能零回归：Agent/文件系统/TOS/搜索/模型配置不受影响。

平台红线（实施中不可违背）：
静态 Go + go:embed（PL-3）；端口 18260/18261 固定且 18261 仅回环（PL-5）；
可写状态仅 data 目录（PL-7）；新增 API 自动纳入 auth/CSRF 中间件（SEC-1/2）；
凭据不入 SQLite（SEC-6）；新 API 必带鉴权/越界测试（Q-2）；后台任务可取消限并发（Q-4）。

## 2. 进程与模块拓扑（现状基础上的增量）

```text
Go Host（:18260，静态二进制，常驻 ~13MB）
 ├─ server/      现有 API + 新增 /api/ai /api/jobs /api/media /api/search/spaces
 ├─ agent/       pi RPC（不重写）
 ├─ ai/          【新增】AI Manager
 │    ├─ registry    ← Model Registry（M01）
 │    ├─ router      能力→模型→Provider 路由
 │    ├─ lifecycle   按需加载/空闲回收/状态机（内存态）
 │    └─ resource    并发与内存预算
 ├─ model/       【新增】Manifest/Artifact/指纹/绑定 Repository
 ├─ jobs/        【新增】Job Scheduler（M03，SQLite 持久化）
 ├─ media/       【新增】Media Manager（M04）
 ├─ search/      现有 Indexer/Store + 新增 space/RRF（M05）
 ├─ nasfs/policy/skills/automation/tosbridge  原样保留
 │
 ├─ HTTP → :18261 local_embed.py      （embedding Provider #1，回环）
 ├─ 子进程 → /opt/pagent-media/local_media.py（ASR/OCR/MobileNet Provider #2）
 ├─ HTTP → 远程 OpenAI 兼容端点        （embedding Provider #3）
 └─ Future: GPU Worker（接口预留，不实现）
```

与 V2 规范的差异（按审计裁定）：
- 不新建独立 AI 守护进程；:18261 Python 服务保留并成为 Provider 之一（规范 §2.2 允许）。
- `search.Embed()`、`extractMedia` 的调用点改为经 ai.Manager，函数签名保留兼容。
- media worker 的可用性判定去掉对 embedcfg.BaseURL 的字符串比较，改由 Registry 声明。

## 3. Model Registry（M01）

数据模型沿用 V2 §3.2 Manifest + §8.2 表结构（ai_models / ai_model_artifacts /
ai_model_bindings）。落地要点：

- **Manifest 来源**：构建期从 embed_catalog.py 引脚表生成 `model-manifests/*.json`
  （脚本 `scripts/gen_model_manifests.sh`，保持 Python 引脚为单源真理）；
  远程 embedding/聊天模型由配置导入生成轻量 Manifest（无 artifact hash → 指纹标记 unverified）。
- **指纹（V2 §4.1）**：
  `sha256(artifact_hash|tokenizer_hash|revision|preprocessing|pooling|normalization|dimensions)`；
  远程 API 模型用 provider+model+revision，无法验证则 `unverified`。
  **替换现有 storeFor 的 sha256(baseURL\0model)**（audit §6）。
- **凭据**：config_json 字段存非敏感参数；api_key 仍只在 embed.cfg.json /
  环境变量（SEC-6），Registry 存引用名。
- **生命周期状态机**（UNINSTALLED→INSTALLED→LOADING→READY→IDLE→UNLOADED）
  全内存实现（进程重启重检测，V2 §8.2 注意事项）；DB 只存事实（装没装、绑定关系）。
- Provider 接口按能力切分（V2 §3.3）：Embedding / ImageEmbedding / OCR / ASR /
  Classification；本地三模型 + 远程端点 + media worker 各实现所需子集。

## 4. Job Scheduler（M03）

表结构沿用 V2 §8.3（ai_jobs / ai_job_items / ai_job_events，租约字段齐全）。
落地要点：

- 首个接入任务：现有 reindex/媒体提取（替换 search.Indexer 的内存 progress）；
  现有 Stop/低速/决策机制映射为 cancel/lowCPU/PAUSED。
- 单进程单 Worker 起步：租约字段仍写入（worker_id=host 实例 id），
  为未来多 Worker/恢复预留，不做分布式。
- CPU 并发默认（V2 §5.4）：Embedding/OCR/ASR/MobileNet/CLIP 各 1，可配置。
- 断点：Item = 文件（视频再分阶段，V2 §5.3）；checkpoint 存阶段完成标记。
- P0 交互检索不进队列（直调）；P1 上传后处理；P2 重建/历史分析。

## 5. Media Manager（M04）

表结构沿用 V2 §8.4。落地要点：
- 现 media_text 保留只读；新提取写入 media_annotations(task=asr/ocr/classification)。
- 现有 local_media.py 进程协议（stdin/stdout JSON+进度行）包装为
  ASR/OCR/Classification Provider；不重写 Python。
- 用户标签（media_tags source=user）与模型标签隔离，模型重识别不覆盖用户标签。
- 上传即返回，识别走 Job Scheduler（P1）。
- MobileNet/CLIP：MobileNet 已在设备；CLIP 第一阶段仅注册与接口预留，
  模型下载沿用 :18261 catalog 模式（新引脚表）。

## 6. Search V2（M05）

表结构沿用 V2 §8.5（ai_index_spaces / ai_index_bindings / chunk_embeddings /
file_index_state）。落地要点：
- legacy 空间注册见 migration-plan §1；旧链路在验证完成前不切换。
- 检索：默认空间 = ai_index_bindings 当前绑定；显式 space_id 参数优先。
- 第一阶段暴力余弦（现状代码路径已是），RRF 融合 FTS5 在
  OPT-1/2（review §4）基础上叠加空间维度。
- CLIP 图片检索：images 走 media_embeddings(space=clip)，文本查询经
  CLIP text encoder 同空间编码——两个编码器必须同指纹空间（V2 §6.3）。

## 7. API（新增，全部落在 auth 中间件后）

沿用 V2 §9 全部端点（/api/ai/*、/api/jobs/*、/api/media/*、/api/search/spaces/*），
外加对现有 /api/search 增加可选 `space_id`/`types`/`mode` 参数（不传=现状行为）。
每个新端点按 Q-2 配套两类测试。

## 8. 实施顺序（V2 §10，结合现状裁剪）

| Phase | 内容 | 前置 |
|---|---|---|
| 0 | 审计（本文档族）✅ | — |
| 1 | Model Registry + AI Manager + Provider 适配（search.Embed 改造、指纹切换、配置导入、/api/ai/models）| Migration 001 |
| 2 | Job Scheduler（Migration 002 + reindex 接入 + /api/jobs）| Phase 1 |
| 3 | Media Manager（Migration 003 + media provider 包装 + 用户标签）| Phase 2 |
| 4 | Search V2（Migration 004/005 + legacy 复制 + 空间切换 + 回归）| Phase 1–3 |
| 5 | 资源治理与硬件接口预留（复用 OPT-9）| 全部 |

每 Phase 独立验收（V2 §12.6）：单测→集成→旧功能回归→数据兼容→资源检查→文档同步。

## 9. 风险与对策

| 风险 | 对策 |
|---|---|
| 指纹切换导致旧索引被判"不属于任何空间"→ 搜索为空 | 迁移期检索仍走旧 file_models 路径（代码不动）；新空间验证后才切默认绑定 |
| 远程 embedding 端点与本地 BGE 维度不同 | Registry 校验 dimensions；不同维度禁止绑到同 space（schema 层 UNIQUE+校验） |
| 3.7GB NAS 内存 | 沿用"单模型常驻+换载卸载"；Job 并发=1 起步；MemoryMax 已有（embed 640M / host 1G） |
| 迁移中途崩溃 | DDL 幂等 + 向量复制 Item 断点 + 备份回退（migration-plan §6） |
| Python worker 与 Registry 状态漂移 | 健康检查以 /catalog 实测为准（V2 §3.5 第 8 条），不信任缓存状态 |
