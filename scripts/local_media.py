"""Extract searchable text from one private, local media file. JSON on stdout."""
import json
import math
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent
sys.path[:0] = [str(ROOT / "runtime"), "/opt/pagent-embed/runtime"]
# Model files resolve like the host (media.Resolve in Go): the worker root
# first, then the service-writable fallback dir passed via PAGENT_MEDIA_MODELS.
FALLBACK = Path(os.getenv("PAGENT_MEDIA_MODELS", "")) if os.getenv("PAGENT_MEDIA_MODELS") else None


def model_path(*parts):
    rel = Path(*parts)
    for base in (ROOT, FALLBACK):
        if base and (base / rel).is_file():
            return str(base / rel)
    return str(ROOT / rel)


def load_labels():
    # catalog downloads ship config.json (id2label); hand deployments may
    # still use a plain labels.txt — either works
    labels = Path(model_path("labels.txt"))
    if labels.is_file():
        return labels.read_text(encoding="utf8").splitlines()
    config = Path(model_path("config.json"))
    if config.is_file():
        mapping = json.loads(config.read_text(encoding="utf8"))["id2label"]
        return [mapping[str(i)] for i in range(len(mapping))]
    return []
THREADS = 1 if os.getenv("PAGENT_MEDIA_LOW_CPU") == "1" else 2
os.environ.update(OPENBLAS_NUM_THREADS="1", OMP_NUM_THREADS=str(THREADS),
                  OPENCV_IO_MAX_IMAGE_PIXELS="36000000")
import numpy as np

# Exclude playlists and external protocols. Input is a private staging file.
# amr/3gp/aiff/rm cover phone recordings, audiobooks and RealMedia; the
# mov/matroska/mpegts/mpeg/ogg containers already cover m4b/mka/mts/ogv/vob.
INPUT = ["-protocol_whitelist", "file", "-format_whitelist",
         "mov,matroska,webm,avi,mpeg,mpegts,flv,asf,wav,mp3,flac,aac,ogg,"
         "amr,3gp,aiff,rm,"
         "image2,png_pipe,jpeg_pipe,webp_pipe,bmp_pipe,tiff_pipe,gif"]
FFMPEG = ["/usr/bin/ffmpeg", "-nostdin", "-loglevel", "error", "-threads", str(THREADS)]


def progress(stage, done=0, total=0):
    if os.getenv("PAGENT_PROGRESS") == "1":
        print(json.dumps(dict(stage=stage, done=done, total=total)), flush=True)


# PAGENT_STRUCTURED=1 (set by the V2 host) additionally emits one
# {"annotations": [...]} object before the final text array, preserving the
# confidences the display lines drop. Legacy hosts never set it and only
# read the final array, so the protocol stays backward compatible.
STRUCTURED = os.getenv("PAGENT_STRUCTURED") == "1"
ANNOTATIONS = []


def record(entry):
    if STRUCTURED:
        ANNOTATIONS.append(entry)


def timestamp(seconds):
    return f"{int(seconds)//60:02d}:{int(seconds)%60:02d}"


def speech(path, duration):
    total = math.ceil(duration / 25)
    progress("speech", 0, total)
    import sherpa_onnx
    recognizer = sherpa_onnx.OfflineRecognizer.from_sense_voice(
        model=model_path("model.int8.onnx"), tokens=model_path("tokens.txt"),
        language="auto", num_threads=THREADS, use_itn=True)
    for start in range(0, math.ceil(duration), 25):
        raw = subprocess.check_output(
            FFMPEG + ["-ss", str(start)] + INPUT + ["-i", path, "-t", "25",
            "-vn", "-ac", "1", "-ar", "16000", "-f", "s16le", "-"], timeout=90)
        if not raw:
            progress("speech", start // 25 + 1, total)
            continue
        samples = np.frombuffer(raw, dtype="<i2").astype(np.float32) / 32768
        if np.max(np.abs(samples)) < 0.005:
            progress("speech", start // 25 + 1, total)
            continue
        stream = recognizer.create_stream()
        stream.accept_waveform(16000, samples)
        recognizer.decode_stream(stream)
        progress("speech", start // 25 + 1, total)
        text = stream.result.text.strip()
        if any(c.isalnum() for c in text):
            record({"task": "asr", "start": start, "text": text})
            yield f"[{timestamp(start)} 语音] {text}"


def vision(path, video, duration):
    stage = "video" if video else "image"
    progress(stage)
    import cv2
    import onnxruntime as ort
    from rapidocr_onnxruntime import RapidOCR
    cv2.setNumThreads(1)
    models = {}
    # custom small OCR models (worker root or fallback dir) override the
    # rapidocr_onnxruntime defaults, exactly as before for the root layout
    has_v6 = (ROOT / "ocr" / "rec.onnx").is_file() or (
        FALLBACK is not None and (FALLBACK / "ocr" / "rec.onnx").is_file())
    if not video and has_v6 and all(Path(model_path("ocr", part)).is_file()
                                  for part in ("det.onnx", "keys.txt")):
        models = {"det_model_path": model_path("ocr", "det.onnx"),
                  "rec_model_path": model_path("ocr", "rec.onnx"),
                  "rec_keys_path": model_path("ocr", "keys.txt")}
    ocr = RapidOCR(intra_op_num_threads=THREADS, inter_op_num_threads=1, **models)
    opts = ort.SessionOptions()
    opts.intra_op_num_threads = THREADS
    opts.inter_op_num_threads = 1
    model = None
    if Path(model_path("mobilenet.onnx")).is_file():
        labels = load_labels()
        if labels:
            model = ort.InferenceSession(model_path("mobilenet.onnx"), opts,
                                         providers=["CPUExecutionProvider"])
    seen = set()
    interval = max(30, math.ceil(duration / 24))
    frames = range(0, max(1, math.ceil(duration)), interval)
    if video and duration < interval:
        frames = [int(duration / 2)]
    for i, start in enumerate(frames):
        progress(stage, i, len(frames))
        args = FFMPEG + (["-ss", str(start)] if video else []) + INPUT
        raw = subprocess.check_output(args + ["-i", path, "-frames:v", "1",
            "-vf", "scale=w='min(1280,iw)':h='min(1280,ih)':force_original_aspect_ratio=decrease",
            "-threads", "1", "-f", "image2pipe", "-vcodec", "png", "-"], timeout=60)
        # audio-only containers classified as video (e.g. .3gp recordings)
        # produce no frames at any position, so skip empty output everywhere.
        if not raw:
            progress(stage, i + 1, len(frames))
            continue
        image = cv2.imdecode(np.frombuffer(raw, np.uint8), cv2.IMREAD_COLOR)
        rows, _ = ocr(image)
        keep = [row for row in rows or [] if row[2] >= 0.55]
        text = " ".join(row[1] for row in keep)
        tag = timestamp(start) + " " if video else ""
        if text and text not in seen:
            seen.add(text)
            record({"task": "ocr", "start": start, "text": text[:6000],
                    "confidence": round(sum(row[2] for row in keep) / len(keep), 3)})
            yield f"[{tag}文字] {text[:6000]}"
        if model is None:
            progress(stage, i + 1, len(frames))
            continue
        rgb = cv2.resize(image, (224, 224))[:, :, ::-1] / 255.
        rgb = (rgb - [0.485, 0.456, 0.406]) / [0.229, 0.224, 0.225]
        tensor = rgb.transpose(2, 0, 1)[None].astype(np.float32)
        scores = model.run(None, {model.get_inputs()[0].name: tensor})[0].flatten()
        probs = np.exp(scores - scores.max())
        probs /= probs.sum()
        order = probs[:len(labels)].argsort()[-3:][::-1]
        names = [labels[i] for i in order if probs[i] >= 0.12]
        progress(stage, i + 1, len(frames))
        if names and tuple(names) not in seen:
            seen.add(tuple(names))
            record({"task": "image_classification", "start": start,
                    "labels": [{"label": labels[i], "confidence": round(float(probs[i]), 3)}
                               for i in order if probs[i] >= 0.12]})
            yield f"[{tag}画面推测] " + "、".join(names)


def extract(kind, path):
    if kind == "image":
        return list(vision(path, False, 0))
    progress("probe")
    probe = subprocess.check_output(["/usr/bin/ffprobe", "-v", "error"] + INPUT +
        ["-show_entries", "format=duration:stream=codec_type", "-of", "json", path], timeout=30)
    info = json.loads(probe)
    duration = float(info["format"]["duration"])
    # Pure audio already streams in 25s segments, so audiobooks longer than
    # one hour are safe; video keeps the 1h cap because frame extraction
    # memory grows with the timeline.
    # TODO(settings): expose both caps from the pagent media settings page
    # instead of this constant (PAGENT_MEDIA_MAX_HOURS_AUDIO / _VIDEO).
    max_seconds = 6 * 3600 if kind == "audio" else 3600
    if not 0 < duration <= max_seconds:
        raise ValueError("duration outside supported range")
    output = []
    if kind == "video":
        output.extend(vision(path, True, duration))
    if any(s["codec_type"] == "audio" for s in info["streams"]):
        output.extend(speech(path, duration))
    return output


if __name__ == "__main__":
    os.nice(10)
    out = extract(sys.argv[1], sys.argv[2])
    if STRUCTURED:
        print(json.dumps({"annotations": ANNOTATIONS}, ensure_ascii=False), flush=True)
    print(json.dumps(out, ensure_ascii=False))
