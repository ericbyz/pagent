"""Pinned ONNX artifacts. Only verified directories become visible to inference."""
import hashlib
import os
from pathlib import Path
import shutil
import tempfile
import threading
from urllib.request import urlopen

ROOT = Path(os.getenv("STATE_DIRECTORY", "/var/lib/pagent-embed"))
ZH = "bge-small-zh-v1.5"
EN = "bge-small-en-v1.5"
MULTI = "paraphrase-multilingual-MiniLM-L12-v2"
ARTIFACTS = {
    ZH: (
        (24010842, "15b717c382bcb518ba457b93ea6850ede7f4f1cd8937454aa06972366cd19bcc"),
        (439125, "48cea5d44424912a6fd1ea647bf4fe50b55ab8b1e5879c3275f80e339e8fae26")),
    EN: (
        (34014426, "6c9c6101a956d62dfb5e7190c538226c0c5bb9cb27b651234b6df063ee7dbfe4"),
        (711396, "d241a60d5e8f04cc1b2b3e9ef7a4921b27bf526d9f6050ab90f9267a1f9e5c66")),
    MULTI: (
        (118308126, "66fc00f5f29afcaff34092e1bdd20008ca3918265a82fb9695a551e510cc4ebc"),
        (17082913, "b60b6b43406a48bf3638526314f3d232d97058bc93472ff2de930d43686fa441")),
}
FILES = (("onnx/model_quantized.onnx", "model.onnx"), ("tokenizer.json", "tokenizer.json"))
lock = threading.Lock()
job = {"model": "", "running": False, "bytes": 0, "error": ""}


def directory(model):
    if model not in ARTIFACTS:
        return None
    for folder in (ROOT / model, Path(".") if model == ZH else None):
        if folder and all((folder / name).is_file() for _, name in FILES):
            return folder
    return None


def size(model):
    return sum(n for n, _ in ARTIFACTS[model])


def catalog():
    with lock:
        return {"models": [{"id": m, "size": size(m), "installed": bool(directory(m))}
                           for m in ARTIFACTS], "job": job.copy()}


def fetch(model, folder, base):
    with lock:
        job["bytes"] = 0
    for (remote, name), (length, digest) in zip(FILES, ARTIFACTS[model]):
        sha = hashlib.sha256()
        with urlopen(base + remote, timeout=45) as response, (folder / name).open("wb") as out:
            while block := response.read(131072):
                if out.tell() + len(block) > length:
                    raise ValueError("size")
                out.write(block)
                sha.update(block)
                with lock:
                    job["bytes"] += len(block)
            if out.tell() != length or sha.hexdigest() != digest:
                raise ValueError("checksum")


def download(model):
    error = ""
    try:
        ROOT.mkdir(parents=True, exist_ok=True)
        if shutil.disk_usage(ROOT).free < size(model) + 64 * 1024**2:
            error = "磁盘可用空间不足"
            return
        with tempfile.TemporaryDirectory(dir=ROOT, prefix=".partial-") as tmp:
            for base in (f"https://www.modelscope.cn/models/Xenova/{model}/resolve/master/",
                         f"https://huggingface.co/Xenova/{model}/resolve/main/"):
                try:
                    fetch(model, Path(tmp), base)
                    break
                except (OSError, ValueError):
                    continue
            else:
                error = "下载或文件校验失败，请检查网络后重试"
                return
            os.rename(tmp, ROOT / model)
    except Exception:
        error = "无法安装模型，请检查存储权限和可用空间"
    finally:
        with lock:
            job.update(running=False, error=error)


def start(model):
    with lock:
        if model not in ARTIFACTS:
            return 400
        if directory(model):
            return 200
        if job["running"]:
            return 409
        job.update(model=model, running=True, bytes=0, error="")
        threading.Thread(target=download, args=(model,), daemon=True).start()
        return 202
