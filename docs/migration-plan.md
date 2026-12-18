# migration-plan（Phase 0 审计交付物）

> 目标：按 V2 规范 §8（SQLite 迁移方案）给出旧库 → 新库的完整映射与执行顺序。
> 现状依据：[database-current-schema.md](database-current-schema.md)（实测 DDL）。
> 原则（V2 §8.1 全文适用）：不删旧表、不清向量、可恢复、后台复制、先备份、保 WAL。

## 0. 旧库 → 新库映射总表

| 旧对象（实测） | 去向 | 方式 | 风险 |
|---|---|---|---|
| chunks(id,path,mtime,pos,text,vec) | 文本列保留；vec → chunk_embeddings(space_id) | INSERT…SELECT 流式复制 | 低 |
| file_models(path,model) | ai_index_spaces 的 legacy 判定输入 | 只读引用，不迁移行 | 低 |
| files(path,name,kind,size,mtime) | **保留原表**；file_index_state 另建 | 不动 | 无 |
| media_text(path,mtime,text) | 保留原表（只读兼容）；后续 media_annotations 并行新增 | 不动 | 无 |
| cleanup_* 触发器 | 保留；新增表各自带 ON DELETE CASCADE | 不动 | 无 |
| embed.cfg.json | ai_models + ai_model_bindings 导入源 | 启动时一次性导入 | 低 |
| models.cfg.json providers | ai_models（provider=openai-compat，capability=chat）| 一次性导入 | 低 |
| embed_catalog.py 引脚表 | ai_model_artifacts（format=onnx,quantization=int8,sha256）| 构建期生成 manifests | 低 |

## 1. 旧向量空间的判定（Migration 005 核心）

现有 `file_models.model = hex(sha256(baseURL + "\x00" + model_name))`。
按值分两类：

```text
baseURL == http://127.0.0.1:18261/v1（本地 ONNX）
    → 模型名 ∈ {bge-small-zh-v1.5, bge-small-en-v1.5, paraphrase-multilingual-MiniLM-L12-v2}
    → artifact sha256 已在 embed_catalog.py 引脚（zh: 15b717c3…）
    → 创建 legacy space：model_fingerprint = V2 §4.1 完整指纹
      （artifact_hash + tokenizer_hash + revision + preprocessing + pooling + normalization + dims）
    → 状态 = legacy（已验证：量化 onnx 是唯一发布格式，历史向量即产自它）
    → 新查询可继续使用该 space（只读检索）

baseURL 为远程 API（如 siliconflow 等历史配置）
    → 无法验证服务端实际模型版本 → space 状态 = legacy_unverified
    → 只读保留；不绑定默认；不参与新空间混算
```

判定实现：迁移 Runner 启动时读 `file_models` DISTINCT model + 历史配置快照
（导入前先解析 embed.cfg.json 存入 ai_models，再按 (baseURL,model) 反查）。

**边界情况**：file_models 只有 path→哈希，无 baseURL 快照。因此：
- 31 当前库只有一种指纹（本地 BGE，实测 3136 行同值，实施时 SQL 确认）；
- 若出现多个指纹且无配置佐证 → 一律 legacy_unverified，宁可重建不混用。

## 2. Migration 序列（每步独立、可失败回滚）

| # | 内容 | 新增对象 | 幂等手段 |
|---|---|---|---|
| 000 | schema_migrations 表 | version/applied_at/checksum | PRAGMA user_version 兜底 |
| 001 | 模型注册表 | ai_models / ai_model_artifacts / ai_model_bindings | CREATE TABLE IF NOT EXISTS |
| 002 | 任务系统 | ai_jobs / ai_job_items / ai_job_events | 同上；偏离 V2 §8.3：idempotency_key 不建唯一索引（由 Store 的 active 检查代替，允许同一选择在完成后再次提交）；ai_jobs 增补 worker_id/lease_until 列（job 级租约恢复） |
| 003 | 媒体管理 | media_assets / media_annotations / media_tags / media_asset_tags / media_embeddings | 同上；media_text 保留（检索转写源），annotations 为结构化层 |
| 004 | 索引空间 | ai_index_spaces / ai_index_bindings / chunk_embeddings / file_index_state | 同上 |
| 005 | legacy 空间注册 | 向 ai_index_spaces 插入 legacy 行（数据行，非 DDL）| UNIQUE(space_type, model_fingerprint) |

顺序注意：
- 004 依赖 001（FK ai_models）；002/003 独立；005 依赖 001+004。
- 000–004 是纯 DDL（毫秒级），启动时同步执行；005 的 legacy 判定 + 向量复制是**后台 Job**。

## 3. 向量复制（后台，非迁移事务内）

```text
Job: legacy_vector_copy（优先级 P2，低并发 1）
  按 space 分组遍历 chunks：
    INSERT OR IGNORE INTO chunk_embeddings(path,mtime,pos,space_id,dimensions,vector,created_at)
    SELECT path,mtime,pos,?,length(vec)/4,vec,strftime('%s','now') FROM chunks
      JOIN file_models USING(path) WHERE file_models.model=? AND NOT EXISTS(...)
  进度按 (path) 计数；失败按 path 重试；完成前旧检索链路不受影响。
```

空间预估（31 实测）：16,440 chunks × 512 维 × 4B ≈ 32 MiB 新增 → 库 ≈ 108 MiB。
NAS 预留 ≥ 300 MiB；复制期间 WAL 增长可控（分批 COMMIT，每 2000 行一批）。

## 4. 配置导入（一次性、可重复执行）

| 源 | 目标 | 规则 |
|---|---|---|
| embed.cfg.json | ai_models(model_id=cfg.Model 或本地名) + ai_model_bindings(document_embedding, is_default=1) | API key **不入库**（仍在 embed.cfg.json 或环境变量；config_json 不含凭据） |
| models.cfg.json providers | ai_models(provider=name, backend=openai-compat, capability=chat) | 同上；api_key 留在原文件，Registry 只存引用 |
| embed_catalog.py 引脚 | manifests/*.json → ai_model_artifacts | 构建期由脚本生成（scripts/gen_model_manifests.sh），保持单源真理 |

导入幂等：以 model_id/binding capability 为键 INSERT OR IGNORE；
文件删除后配置残留无害（Registry 标记 artifact missing）。

## 5. 兼容期行为（迁移未完成 = 旧链路照常）

| 阶段 | 查询 | 索引 |
|---|---|---|
| 复制进行中 | hybrid 继续读 chunks+file_models（现状代码不动） | 新索引写入 chunk_embeddings |
| 复制完成+验证 | /api/search 加 `space` 感知；默认绑定切到新 space | 双写停止，旧 chunks.vec 冻结 |
| 回退 | 绑定切回 legacy space / 或删除 ai_index_bindings 行 | 旧表从未改动，回退零成本 |

验证（切换默认绑定前的门禁）：
1. chunk_embeddings 行数 ≥ chunks JOIN file_models 行数（当前指纹组）；
2. 抽样 20 条旧向量与新表逐字节相等；
3. /api/search 抽样查询新旧 space 结果一致（同一指纹前提）。

## 6. 回滚与备份

- 执行任何迁移前：`cp search.db search.db.bak-V2`（含 -wal/-shm 静止后）；
- Runner 记录 checksum；版本回退 = 旧二进制直接跑（新表对旧代码不可见，无破坏）；
- 旧程序兼容性：旧代码 CREATE TABLE IF NOT EXISTS 不认识新表 → 无影响；
  唯一注意点是旧代码可能 VACUUM（现状代码无 VACUUM 调用，已确认）。

## 7. 验收清单（对应 V2 §12.3）

- [ ] 迁移后旧接口 `/api/search`、`/api/library`、浏览/检索行为不变（回归测试）
- [ ] `go test ./...` 全绿 + 新增 store/space 单测
- [ ] 31 设备：迁移前后文件数/块数一致（37,362 / 16,440 对账）
- [ ] legacy space 指纹与 embed_catalog 引脚可对上（sha256 逐字节）
- [ ] 复制 Job 中断重启可续（Item 级断点）
- [ ] 数据库中 grep 无明文 API key（SEC-6）
