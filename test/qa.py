"""Run on a dedicated idle pagent instance. Each case switches the active session."""
import argparse
import json
import re
import time
from pathlib import Path
from urllib.request import Request, urlopen


def check(answer, rules, versions, tools, required):
    errors = []
    for rule in rules:
        pattern = rule.lstrip("!")
        for key in ("version", "pi"):
            pattern = pattern.replace("{" + key + "}", re.escape(versions[key]))
        if bool(re.search(pattern, answer.strip(), re.I)) == rule.startswith("!"):
            errors.append(rule)
    if not answer.strip():
        errors.append("empty")
    if set(tools) != ({required} if required else set()):
        errors.append("unexpected or missing tool")
    return errors


def run(base, cases):
    def api(path, body=None):
        data = None if body is None else (json.dumps(body).encode() if body else b"")
        req = Request(base + "/api/" + path, data, {"Content-Type": "application/json"})
        with urlopen(req, timeout=20) as response:
            return json.load(response)

    versions = api("version")
    models = api("models")
    if not models["configured"]:
        raise SystemExit("No model configured. No sessions created.")
    model = models["providers"][models["active"]]["model"]
    passed = 0
    for case in cases:
        api("chat/new", {})
        ok = True
        for question, *rules in case["turns"]:
            tools, failures = [], []
            answer = ""
            started = False
            with urlopen(base + "/api/chat/events", timeout=30) as stream:
                if stream.readline().strip() != b"event: ready":
                    raise RuntimeError("SSE not ready")
                start = time.monotonic()
                api("chat/prompt", {"message": question})
                for line in stream:
                    if time.monotonic() - start > 120:
                        api("chat/abort", {})
                        raise TimeoutError(case["id"])
                    if not line.startswith(b"data:"):
                        continue
                    ev = json.loads(line[5:])
                    kind = ev.get("type")
                    if kind == "agent_start":
                        started = True
                    if not started:
                        continue
                    if kind == "extension_ui_request" and ev["method"] in ("confirm", "select", "input"):
                        api("chat/ui-response", {"id": ev["id"], "cancelled": True})
                        failures.append("permission requested")
                    if kind == "tool_execution_start":
                        tools.append(ev["toolName"])
                    if kind == "tool_execution_end" and ev.get("isError"):
                        failures.append("tool error")
                    if kind == "message_end" and ev["message"]["role"] == "assistant":
                        msg = ev["message"]
                        answer = "".join(p["text"] for p in msg["content"] if p["type"] == "text")
                        if msg.get("stopReason") in ("error", "aborted", "length"):
                            failures.append(msg["stopReason"])
                    if kind == "agent_settled":
                        if ev.get("aborted"):
                            failures.append("aborted")
                        break
                else:
                    raise RuntimeError("SSE disconnected")
            failures.extend(check(answer, rules, versions, tools, case.get("tool")))
            ok = ok and not failures
            print(json.dumps(dict(id=case["id"], model=model, question=question,
                                  answer=answer, tools=tools, errors=failures,
                                  seconds=round(time.monotonic()-start, 2)),
                             ensure_ascii=False), flush=True)
        passed += int(ok)
    print(json.dumps(dict(passed=passed, cases=len(cases), version=versions["version"])))
    return int(passed != len(cases))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", help="Dedicated server URL, e.g. http://127.0.0.1:18290")
    parser.add_argument("--smoke", action="store_true", help="Only test the first reply")
    args = parser.parse_args()
    suite = json.loads(Path(__file__).with_suffix(".json").read_text(encoding="utf8"))
    raise SystemExit(run(args.base.rstrip("/"), suite[:1] if args.smoke else suite))
