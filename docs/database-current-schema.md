# database-current-schema（Phase 0 审计交付物）

> 数据来源：TNAS 10.18.8.31（ly-831，x86_64）`/usr/local/pagent/data/search.db`，
> 经 `sqlite_master` 与 `PRAGMA table_info` 实测提取（2026-12-18）。
> 部署版本 `pagent/0.2.8-office`，对应仓库 `main @ aa5d69b`。
> 本文档是 V2 迁移（migration-plan.md）的唯一权威现状依据。

## 1. 数据库总体

| 项 | 值 |
|---|---|
| 文件 | `/usr/local/pagent/data/search.db`（79,765,504 字节 ≈ 76 MiB） |
| journal_mode | `wal` |
| page_size | 4096 |
| 属主/权限 | `pagent:pagent` 0600 |
| 模式管理 | 无 schema_migrations；DDL 由 `internal/search/store.go:Open()` 每次启动 `CREATE TABLE IF NOT EXISTS` |

## 2. 实测 DDL（sqlite_master 原文）

```sql
CREATE TABLE chunks (
    id     INTEGER PRIMARY KEY,      -- rowid 别名，非 (path,mtime,pos) 复合主键
    path   TEXT NOT NULL,
    mtime  INTEGER NOT NULL,
    pos    INTEGER NOT NULL,         -- 块序号，从 0 计（store.go 查询后 +1 展示）
    text   TEXT NOT NULL,
    vec    BLOB NOT NULL             -- float32 小端，4*dim 字节
);
CREATE INDEX idx_chunks_path ON chunks(path);

CREATE TABLE files (
    path  TEXT PRIMARY KEY,
    name  TEXT NOT NULL,
    kind  TEXT NOT NULL,             -- classify(ext)：doc/media/image/audio/video/other
    size  INTEGER NOT NULL,
    mtime INTEGER NOT NULL
);
CREATE INDEX idx_files_kind ON files(kind);

CREATE TABLE file_models (path TEXT PRIMARY KEY, model TEXT NOT NULL);
-- model = hex(sha256(baseURL + "\x00" + model_name))，64 字符
-- 生成处：internal/search/indexer.go storeFor()

CREATE TRIGGER cleanup_file_model AFTER DELETE ON chunks BEGIN
    DELETE FROM file_models WHERE path=OLD.path;
END;

CREATE TABLE media_text (path TEXT PRIMARY KEY, mtime INTEGER NOT NULL, text TEXT NOT NULL);

CREATE TRIGGER cleanup_media AFTER DELETE ON chunks BEGIN
    DELETE FROM media_text WHERE path=OLD.path;
END;
```

## 3. 实测行数（31 设备）

| 表 | 行数 | 说明 |
|---|---|---|
| chunks | 16,440 | 已嵌入文本块 |
| files | 37,362 | 目录浏览元数据（含未嵌入的媒体文件） |
| file_models | 3,136 | 仅记录有向量文件的所属"模型指纹" |
| media_text | 1,140 | ASR/OCR 提取文本 |

## 4. 与 V2 规范假设的差异（重要）

V2 规范 §8.5 假设 chunks 主键为 (path, mtime, pos)。实测不符：

| V2 假设 | 实际 | 迁移影响 |
|---|---|---|
| chunks PK = (path,mtime,pos) | `id INTEGER PRIMARY KEY`（rowid） | 新 `chunk_embeddings` 以 (path,mtime,pos,space_id) 为 PK，从旧行提取三列即可，无键冲突风险 |
| mtime 可能非整数 | `INTEGER NOT NULL`（Unix 秒） | 直接映射 |
| 独立向量库 | 向量与文本同库同表 | 复制按行流式进行，无需跨库 |
| file_models 记录模型版本 | 仅 path→指纹哈希，无时间戳/无空间概念 | 旧空间指纹可从 embed.cfg.json + file_models.model 反推 |

## 5. 现有访问路径（代码事实）

| 入口 | 行为 |
|---|---|
| `storeFor(cfg)` indexer.go:177 | 打开 store 并计算 `st.model = sha256(baseURL+"\0"+model)`；查询时以 `model=?` 过滤 chunks |
| `Search/hybridIn` store.go:374 | **全表扫描** chunks LEFT JOIN file_models，Go 内逐行 decode BLOB 算余弦；文件名 `instr(lower(name),?)` 全表扫 |
| `UpsertPath` | 删该 path 全部行再插入（重索引=整文件重写）；触发器级联清理 file_models/media_text |
| `KnownMtimes` | 索引器用 mtime 比对做增量 |
| 打开方式 | 每查询/每任务**短生命周期** handle（`openStore` → open/close），无长连接池 |

## 6. 其他数据文件（同目录）

| 文件 | 内容 | 权限 |
|---|---|---|
| embed.cfg.json | `{base_url, api_key, model}`（31 上指向 `http://127.0.0.1:18261/v1` + `bge-small-zh-v1.5`） | 0600 |
| models.cfg.json | 聊天 providers（31 上 1 个 DeepSeek，**含明文 key——文档一律脱敏**） | 0600 |
| library.json | 资料库根列表 | 0600 |
| sessions/、skills/、workspace/、pi-home/ | pi 会话 JSONL、技能、工作区 | 0700 |

## 7. 结论（迁移前提确认）

1. 旧库四表全部保留，Migration 001–005 全部走「新增表」路径（与 V2 §8.1 一致）。
2. `chunks.id` rowid 主键意味着新表可以用 (path,mtime,pos) 精确对应旧行，
   复制 SQL 用 `INSERT ... SELECT` 即可，不需要应用层搬运。
3. 旧向量空间判定：`file_models.model` 已有 64 位 hex 指纹，可映射为 legacy space，
   但该指纹混入 baseURL，与 V2 §4.1「指纹不含端点」冲突 → 见 migration-plan.md 的
   legacy_unverified 判定流程。
4. 76 MiB 库 + WAL：全量向量复制放后台 Job；迁移前备份 `search.db` +
   `search.db-wal`/`-shm`，磁盘空间预留 ≥ 2×当前库大小。
