"""Run on a Linux pagent device with pi, bridge and local BGE installed.

python3 test/device_regression.py [/path/to/pagent]
Always launches a private test instance and a loopback chat stub. Requires
no TOS credentials, external provider or access to the live data tree.
"""
import io
import json
import os
from pathlib import Path
import signal
import socket
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen
import zipfile


class Chat(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        msgs = body["messages"]
        end = "stop"
        if "MARKET_HOLD" in str(msgs[-1]):
            self.server.started.set()
            self.server.release.wait(12)
        if "MARKET_PROBE" in str(msgs[-1]):
            # Verify that real pi expanded the skill into the model request.
            text = msgs[-1]["content"]
            if isinstance(text, list):
                text = "".join(part.get("text", "") for part in text)
            match = '<skill name="' + self.server.skill + '"' in text and self.server.marker in text
            delta = {"content": "MARKET_OK" if match else "MARKET_RAW"}
        elif msgs[-1]["role"] == "tool":
            content = "TOOL_OK" if "qa_marker" in str(msgs[-1]) else "TOOL_FAILED"
            delta = {"content": content}
        elif "check_search" in str(msgs[-1]):
            end = "tool_calls"
            delta = {"tool_calls": [{"index": 0, "id": "call_search", "type": "function",
                     "function": {"name": "pagent_search",
                                  "arguments": json.dumps({"q": "照片备份保留多久", "limit": 1})}}]}
        elif "check_tool" in str(msgs[-1]):
            end = "tool_calls"
            delta = {"tool_calls": [{"index": 0, "id": "call_qa", "type": "function",
                     "function": {"name": "pagent_fs_read",
                                  "arguments": json.dumps({"path": self.server.sample})}}]}
        else:
            delta = {"content": "QA_REPLY"}
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for data, finish in [({"role": "assistant"}, None), (delta, None), ({}, end)]:
            event = {"id": "chatcmpl-qa", "object": "chat.completion.chunk", "model": body["model"],
                     "choices": [{"index": 0, "delta": data, "finish_reason": finish}]}
            self.wfile.write(("data: " + json.dumps(event) + "\n\n").encode())
        self.wfile.write(b"data: [DONE]\n\n")


def run(root, stub, port):
    api = "http://127.0.0.1:%d/api/" % port
    data = root / "data"
    folder = root / "fixtures"
    folder.mkdir()
    data.mkdir()
    stub.sample = str(folder / "backup.txt")
    Path(stub.sample).write_text("qa_marker 云杉计划每周备份照片，保留三十天。")
    (folder / "food.md").write_text("红烧牛肉的烹饪方法是小火慢炖。")
    embed = {"base_url": "http://127.0.0.1:18261/v1", "model": "bge-small-zh-v1.5"}
    (data / "embed.cfg.json").write_text(json.dumps(embed))
    cfg = root / "config.json"
    cfg.write_text(json.dumps({"port": port, "data_dir": str(data), "policy_preset": "read-only",
                               "fs_roots": [{"path": str(folder), "mode": "ro"}]}))
    log = root / "app.log"
    env = dict(HOME=str(root), PATH="/usr/local/bin:/usr/bin:/bin", LANG="C.UTF-8",
               PAGENT_CONFIG=str(cfg), PAGENT_SOCK=str(root / "qa.sock"),
               PAGENT_DEV_USER="qatest", PAGENT_ALLOW_ANY_LIBRARY_ROOT="1")
    binary = sys.argv[1] if len(sys.argv) > 1 else "/usr/local/pagent/bin/pagent"
    failures = []
    passed = []

    def call(path, body=None, method=None, status=200, upload=False):
        headers = {"X-Pagent-Client": "web", "Content-Type": "application/json"}
        if upload:
            headers["Content-Type"] = "multipart/form-data; boundary=QA"
            body = (b'--QA\r\nContent-Disposition: form-data; name="file"; filename="qa.zip"\r\n'
                    b'Content-Type: application/zip\r\n\r\n' + body + b'\r\n--QA--\r\n')
        elif body is not None:
            body = json.dumps(body).encode()
        try:
            resp = urlopen(Request(api + path, body, headers, method=method), timeout=30)
        except HTTPError as e:
            resp = e
        with resp:
            raw = resp.read()
            assert resp.status == status, (path, resp.status, raw[:220])
            if path.startswith("fs/download"):
                return raw
            return json.loads(raw)

    def check(label, fn):
        try:
            fn()
            passed.append(label)
            print("PASS", label, flush=True)
        except Exception as exc:
            failures.append(label)
            print("FAIL", label, repr(exc), flush=True)

    def library():
        t = time.monotonic()
        call("library")
        print("library first ms", round((time.monotonic()-t)*1000, 2))
        timings = []
        for _ in range(30):
            t = time.monotonic()
            call("library")
            timings.append((time.monotonic()-t)*1000)
        print("library median/p95 ms", round(statistics.median(timings), 2), round(sorted(timings)[28], 2))

    def inheritance():
        assert call("embed")["model"] == embed["model"]

    def spaces():
        assert isinstance(call("search/spaces")["spaces"], list)
        sp = call("search/spaces", {})
        key = "search/spaces/" + sp["space_id"]
        call(key + "/activate", {}, status=409)
        call(key + "/build", {}, status=409)
        call(key, method="DELETE")

    def space_build():
        (data / "library.json").write_text(json.dumps({"roots": [str(folder)]}))
        sp = call("search/spaces", {})
        key = "search/spaces/" + sp["space_id"]
        call(key + "/build", {}, status=202)
        for _ in range(80):
            row = next(x for x in call("search/spaces")["spaces"] if x["space_id"] == sp["space_id"])
            if row["status"] != "building":
                break
            time.sleep(.15)
        assert row["status"] == "active" and row["chunks"] == 2, row
        call(key + "/activate", {})
        call(key, method="DELETE", status=409)

    def settings():
        call("ui-prefs", {"locale": "zh-CN"}, "PUT")
        assert call("ui-prefs")["locale"] == "zh-CN"
        call("policy", {"preset": "read-only"}, "PUT")
        assert call("policy")["preset"] == "read-only"
        call("policy/grants")
        for path in ["ai/capabilities", "ai/models", "embed/local", "media/local", "media/assets"]:
            call(path)

    def files():
        d = str(data / "users/qatest/workspace/test")
        p = d + "/test.txt"
        call("fs/mkdir", {"path": d})
        call("fs/write", {"path": p, "content": "hello qa"})
        call("fs/write", {"path": p, "content": "oops"}, status=400)
        assert call("fs/read?path="+p)["content"] == "hello qa"
        assert call("fs/read?path="+p+"&limit=3&offset=2")["content"] == "llo"
        assert call("fs/list", {"path": d})[0]["name"] == "test.txt"
        assert call("fs/search?path="+d+"&query=hello")
        call("fs/usage?path="+d)
        assert call("fs/download?path="+p) == b"hello qa"
        call("fs/upload?path="+p, b"binary\x00test", upload=True)
        assert call("fs/download?path="+p) == b"binary\x00test"
        call("fs/move", {"from": p, "to": p+"2"})
        call("fs/remove", {"path": p+"2"})
        assert not call("fs/list", {"path": d})

    def skills():
        for desc in ["first", "updated"]:
            buf = io.BytesIO()
            with zipfile.ZipFile(buf, "w") as z:
                z.writestr("SKILL.md", "---\nname: qa-test\ndescription: "+desc+"\n---\nhello")
            assert call("skills", buf.getvalue(), upload=True)["description"] == desc
        assert any(x["name"] == "qa-test" for x in call("skills"))
        call("skills/qa-test", method="DELETE")
        assert not any(x["name"] == "qa-test" for x in call("skills"))

    def index():
        call("embed", embed, "PUT")
        paths = {"paths": [str(folder)]}
        call("library/roots", paths, "PUT")
        call("search/reindex", paths, status=202)
        for _ in range(100):
            state = call("search/status")
            if not state["running"]:
                break
            time.sleep(.15)
        assert not state["running"] and state["chunks"] == 2, state
        assert call("library?limit=1")["total"] == 2
        assert "backup.txt" in str(call("search?" + urlencode({"q": "照片备份保留多久"}))[0])
        assert "food.md" in str(call("search?" + urlencode({"q": "牛肉怎么炖"}))[0])
        assert call("jobs")["jobs"]
        call("search/stop", {})

    def models():
        p = {"base_url": "http://127.0.0.1:%d/v1" % stub.server_port, "model": "qa-model",
             "api_key": "dummy-not-real", "name": "test", "api": "openai-completions"}
        call("models", {"providers": [p], "active": 0}, "PUT")
        assert "dummy-not-real" not in str(call("models"))

    def market():
        listings = call("skills/market")
        assert len(listings) >= 3
        for item in listings:
            name = stub.skill = item["name"]
            path = "skills/market/" + name
            files = call(path)
            stub.marker = files["SKILL.md"].split("\n---", 1)[1].strip().splitlines()[0][:36]
            assert call(path, {}, status=201)["name"] == name
            call(path, {}, status=409)
            assert any(s["name"] == name and s.get("market") for s in call("skills"))
            prompt = {"prompt": "/skill:" + name + " MARKET_PROBE"}
            result = call("automations/run", prompt)
            assert result["text"] == "MARKET_OK", (name, result)
            call("skills/" + name, method="DELETE")
            assert not any(s["name"] == name for s in call("skills"))
            print("verified skill", name)
        assert call("automations/run", prompt)["text"] == "MARKET_RAW"

    def market_chat():
        # Simulate two tabs. Hold the model response until the second tab
        # has tried to change skills, then resume the same chat after removal.
        name = stub.skill = "meeting-minutes"
        path = "skills/market/" + name
        stub.marker = call(path)["SKILL.md"].split("\n---", 1)[1].strip().splitlines()[0][:36]
        stub.started, stub.release = threading.Event(), threading.Event()
        call(path, {}, status=201)
        prompt = "/skill:" + name + " MARKET_PROBE MARKET_HOLD"
        with urlopen(api + "chat/events", timeout=25) as events:
            call("chat/prompt", {"message": prompt}, status=202)
            try:
                assert stub.started.wait(10)
                call("skills/market/internal-comms", {}, status=409)
                call("skills/" + name, method="DELETE", status=409)
            finally:
                stub.release.set()
            assert any(b"agent_settled" in line for line in events)
        assert "MARKET_OK" in str(call("chat/history"))
        before = call("chat/sessions")[0]
        assert before["title"] == prompt, before
        call("skills/" + name, method="DELETE")
        with urlopen(api + "chat/events", timeout=25) as events:
            call("chat/prompt", {"message": "continue session"}, status=202)
            assert any(b"agent_settled" in line for line in events)
        history = str(call("chat/history"))
        assert "MARKET_OK" in history and "continue session" in history
        assert before["id"] == call("chat/sessions")[0]["id"]

    def automation():
        tasks = [{"name": "qa", "prompt": "test", "interval_m": 60, "enabled": False}]
        call("automations", {"tasks": tasks}, "PUT")
        assert call("automations")[0]["name"] == "qa"
        call("automations", {"tasks": []}, "PUT")
        res = call("automations/run", {"prompt": "check_tool"})
        assert "TOOL_OK" in res["text"], res
        assert not call("chat/sessions")

    def retrieval():
        result = call("automations/run", {"prompt": "check_search"})
        assert result["text"] == "TOOL_OK", result
        assert not call("chat/sessions")

    def chat():
        call("chat/prompt", {"message": ""}, status=400)
        with urlopen(api+"chat/events", timeout=22) as events:
            call("chat/prompt", {"message": "check_tool"}, status=202)
            seen = []
            for line in events:
                seen.append(line)
                if b"agent_settled" in line:
                    break
            assert b"text_delta" in b"".join(seen)
        assert "TOOL_OK" in str(call("chat/history"))
        assert call("chat/models")
        path = call("chat/sessions")[0]["path"]
        call("chat/session/rename", {"path": path, "name": "QA对话"})
        call("chat/new", {})
        assert call("chat/sessions")[0]["title"] == "QA对话"
        call("chat/session/switch", {"path": path})
        assert "TOOL_OK" in str(call("chat/history"))
        call("chat/abort", {})
        call("chat/new", {})
        call("chat/sessions?" + urlencode({"path": path}), method="DELETE")
        assert not call("chat/sessions")

    with log.open("w") as f:
        proc = subprocess.Popen([str(Path(binary).resolve()), "serve"], cwd=root, env=env,
                                stdout=f, stderr=f, start_new_session=True)
    try:
        for _ in range(80):
            if proc.poll() is not None:
                raise RuntimeError(log.read_text()[-500:])
            if (root / "qa.sock").exists():
                try:
                    if call("auth")["user"]["name"] == "qatest":
                        break
                except OSError:
                    pass
            time.sleep(.05)
        else:
            raise RuntimeError("instance did not start")
        for fn in [library, inheritance, settings, spaces, space_build, files, skills, index, models, automation, retrieval, chat, market, market_chat]:
            check(fn.__name__, fn)
    finally:
        if proc.poll() is None:
            os.killpg(proc.pid, signal.SIGTERM)
            try:
                proc.wait(6)
            except subprocess.TimeoutExpired:
                os.killpg(proc.pid, signal.SIGKILL)
                proc.wait()
        if failures:
            for line in log.read_text().splitlines():
                if "WARN" in line or "ERROR" in line or "status=5" in line:
                    print(line[:300])
    print("passed", len(passed), "failed", failures)
    return int(bool(failures))


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Assertions required")
    with tempfile.TemporaryDirectory(prefix="pagent-regression-") as tmp, \
            ThreadingHTTPServer(("127.0.0.1", 0), Chat) as httpd:
        threading.Thread(target=httpd.serve_forever, daemon=True).start()
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        sys.exit(run(Path(tmp), httpd, port))
