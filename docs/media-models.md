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

## 3. 统一模型管理（对齐路线图 §16 "Registry 单轨化"）

现状是三层各自为政：聊天 modelcfg（Go 配置）、语义检索 embed catalog
（:18261 Python 引脚表 + sha256 + ModelScope/HF 双源）、媒体模型（无任何
通道，靠手工 root 部署）。目标形态是单一 Registry：

- **待办 A（媒体在线下载通道）**：仿 embed_catalog 增加 `media catalog`，
  但**引脚表不能凭空补**——SenseVoice int8 / PP-OCRv6 / MobileNet 的原始
  artifact 是手工准备的，来源与哈希没有记录（ModelScope 上确认无
  sherpa-onnx SenseVoice 镜像；RapidAI/RapidOCR 的 v4/v5 mobile onnx 与
  本仓库期望的 pip 包文件名/哈希未核对）。需要先由设备侧提供原始文件
  （或确认来源与 sha256），再落引脚表，禁止拍脑袋填哈希。
- **待办 B**：modelcfg/embedcfg/媒体 catalog → Registry 单轨化
  （review-2026-12-17 §16 已列）。
- **临时人工路径（本次已打通）**：管理员将模型文件放入
  `/usr/local/pagent/data/media/`（或 root 放 `/opt/pagent-media`），
  设置页媒体 tab 即显示"未部署 → 已就绪"，无需重启服务。

## 4. 31 设备修复步骤（当前无在线下载时的最短路径）

1. 用原部署渠道拿到 4 组模型文件（同表 1 路径布局）。
2. `scp` 到 31 后：`sudo cp -a <files> /usr/local/pagent/data/media/`
   （目录属主 pagent:pagent；或 root 拷到 /opt/pagent-media）。
3. 刷新设置 → 模型管理 → 媒体识别：四行应全部变为"已就绪/使用中"，
   `media_gate` 保持全绿。
4. 在资料库勾选目录 + 本地媒体识别，开始索引验证。
