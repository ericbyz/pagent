# 媒体模型层：现状、修复路径与统一管理待办

> 2026-12-24。由「媒体识别全部报组件缺失」与「对话模型删除不生效」两个反馈触发。

## 1. 「组件缺失」是真缺还是假缺

**真缺。** `internal/search/media.go` 的 `modelInventory` 对 4 个媒体模型做的是
worker 目录（`/opt/pagent-media`）下的**实际文件检查**，缺哪个文件都会如实上报。
31（TNAS 10.18.8.31）上只部署过 `local_media.py`（build/deploy-office.sh 只拷贝
这一个文件），模型文件从未随包分发，也没有任何在线安装通道 —— 与语义检索
（:18261 catalog 引脚表 + sha256 + 下载）不同。

| 模型 | 需要的文件（worker 根相对） | 用途 |
|---|---|---|
| SenseVoice INT8 | `model.int8.onnx` `tokens.txt` | 语音转写（必需） |
| PP-OCRv6 Small | `ocr/det.onnx` `ocr/rec.onnx` `ocr/keys.txt` | 图片文字（缺省回退内置 PP-OCRv4） |
| PP-OCRv4 | `runtime/rapidocr_onnxruntime/models/ch_PP-OCRv4_{det,rec}_infer.onnx` + cls | 视频抽帧 OCR（随 pip 包部署） |
| MobileNet V2 | `mobilenet.onnx` `labels.txt` | 画面分类 |

另有 worker 级门控（`media_gate`）：`/opt/pagent-media/local_media.py`、
`/usr/bin/{ffmpeg,ffprobe,python3}`。门控不过时整个媒体识别不可用，与模型无关。

## 2. 本次修复（commit 99a80d0 之后）

1. **删除对话模型立即生效**（bug1）：删除走确认弹窗 + 立即 PUT
   `/api/models`，不再依赖底部"保存对话模型"（那仍保留给编辑/默认项）。
2. **精确诊断**：`/api/search/status` 新增 `media_gate`（worker/ffmpeg/
   ffprobe/python）与每个模型的 `missing` 文件清单；前端媒体 tab 区分
   "worker 未部署 / 缺 ffmpeg" 与 "模型未部署"，并列出缺的文件名。
3. **免 root 部署路径**：媒体模型解析支持回退目录 `<data>/media`
   （`media.Resolve`，Go 与 worker 子进程 `PAGENT_MEDIA_MODELS` 同序：
   worker 根优先、数据目录其次）。把文件放进数据目录即可被识别，
   服务账号可写，无需 sudo；指纹/清单/索引失效逻辑同步走该解析器。
4. 前端"组件缺失"改为"未部署"并附缺失文件清单与部署位置说明。

## 3. 在线下载通道（2026-12-25 落地，对齐路线图 §16 "Registry 单轨化"）

`internal/media/catalog.go`：引脚表（size + sha256）+ 下载 job + 多镜像
依次重试，`GET/POST /api/media/local`（读任意用户 / 下载仅管理员），
落盘到 `<data>/media`（media.Resolve 回退目录，worker 经
`PAGENT_MEDIA_MODELS` 同步）。UI 与语义检索同款：模型行 + "下载到 NAS"
+ 进度百分比 + 就绪标签。

引脚来源（全部实测核验，禁止拍脑袋填哈希）：

| 模型 | 上游 | 说明 |
|---|---|---|
| SenseVoice INT8 | `csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17`（hf-mirror → HF） | model.int8.onnx 239233841 / c71f0ce0…，tokens.txt 315894 / f449eb28… |
| RapidOCR Small | `RapidAI/RapidOCR`（ModelScope → hf-mirror） | PP-OCRv4 mobile det/rec + ppocr_keys_v1，哈希逐一核验 |
| MobileNet V2 | `onnx-community/mobilenet_v2_1.0_224-ONNX`（hf-mirror → HF） | onnx/model.onnx 14002696 / 2e731702… + config.json（labels 走 id2label 回退） |

说明：PP-OCRv6 小模型槽位由 RapidOCR 官方 v4 mobile 转换件替代（worker
经 ocr/ 覆盖路径加载，与内置 PP-OCRv4 互为备份）；PP-OCRv4 行仍随媒体
组件运行时（pip 包）提供，不在线下载。

## 4. 31 设备修复步骤

1. 部署新版本后打开 设置 → 模型管理 → 媒体识别，逐个点"下载到 NAS"
   （语音转写 239MB，视网络几分钟）。
2. 媒体 worker / ffmpeg 缺失时先安装媒体组件包（顶部一行提示）。
3. 资料库勾选目录 + 本地媒体识别，开始索引验证。

待办 B：modelcfg/embedcfg/媒体 catalog → Registry 单轨化
（review-2026-12-17 §16 已列）。
