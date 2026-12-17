"""Loopback-only OpenAI embeddings adapter for installed ONNX models."""
import json
from http.server import BaseHTTPRequestHandler, HTTPServer

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

import embed_catalog as catalog

active = None
session = tokenizer = None
options = ort.SessionOptions()
options.intra_op_num_threads = 2
options.inter_op_num_threads = 1
options.add_session_config_entry("session.intra_op.allow_spinning", "0")
options.enable_cpu_mem_arena = False


def load(model):
    global active, session, tokenizer
    if model == active:
        return
    folder = catalog.directory(model)
    if not folder:
        raise ValueError("not installed")
    # HTTPServer serializes inference. Release the previous model before loading.
    active = session = tokenizer = None
    tokenizer = Tokenizer.from_file(str(folder / "tokenizer.json"))
    tokenizer.enable_truncation(max_length=512)
    pad = tokenizer.token_to_id("<pad>") if model == catalog.MULTI else 0
    tokenizer.enable_padding(pad_id=pad or 0)
    session = ort.InferenceSession(str(folder / "model.onnx"), options,
                                   providers=["CPUExecutionProvider"])
    active = model


def vectors(texts):
    # Limit padding and peak memory on low-RAM NAS devices.
    batch = 1 if active == catalog.MULTI else 4
    for offset in range(0, len(texts), batch):
        enc = tokenizer.encode_batch(texts[offset:offset+batch])
        inputs = {
            "input_ids": np.asarray([e.ids for e in enc], dtype=np.int64),
            "attention_mask": np.asarray([e.attention_mask for e in enc], dtype=np.int64),
            "token_type_ids": np.asarray([e.type_ids for e in enc], dtype=np.int64),
        }
        hidden = session.run(None, {i.name: inputs[i.name] for i in session.get_inputs()})[0]
        if active == catalog.MULTI:
            mask = inputs["attention_mask"][:, :, None].astype(np.float32)
            cls = (hidden * mask).sum(axis=1) / np.maximum(mask.sum(axis=1), 1)
        else:
            cls = hidden[:, 0, :]
        yield from (cls / np.maximum(np.linalg.norm(cls, axis=1, keepdims=True), 1e-12)).tolist()


class Handler(BaseHTTPRequestHandler):
    timeout = 10

    def log_message(self, *args):
        pass

    def send_json(self, status, value):
        body = json.dumps(value, allow_nan=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/catalog":
            return self.send_json(200, catalog.catalog())
        self.send_error(404)

    def do_POST(self):
        if self.path not in ("/catalog", "/v1/embeddings"):
            return self.send_error(404)
        try:
            size = int(self.headers.get("Content-Length", 0))
            if not 0 < size <= 262144:
                return self.send_error(413)
            request = json.loads(self.rfile.read(size))
            model = request["model"]
            if not isinstance(model, str):
                return self.send_error(400)
            if self.path == "/catalog":
                return self.send_json(catalog.start(model), catalog.catalog())
            texts = request["input"]
            if isinstance(texts, str):
                texts = [texts]
            if (not catalog.directory(model) or not isinstance(texts, list)
                    or not 1 <= len(texts) <= 16
                    or not all(isinstance(t, str) for t in texts)):
                return self.send_error(400)
        except (ValueError, KeyError, TypeError):
            return self.send_error(400)
        try:
            load(model)
            data = [{"index": i, "embedding": v} for i, v in enumerate(vectors(texts))]
        except Exception:
            return self.send_error(503)
        self.send_json(200, {"model": model, "data": data})


if __name__ == "__main__":
    HTTPServer(("127.0.0.1", 18261), Handler).serve_forever()
