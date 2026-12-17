import json

f = "/usr/local/pagent/data/sessions/2026-12-17T05-58-25-666Z_01a28294-9682-7438-a748-6a6a87ad4003.jsonl"
lines = open(f).read().splitlines()
name = ""
for line in lines:
    try:
        o = json.loads(line)
    except Exception:
        continue
    if o.get("type") == "message" and (o.get("message") or {}).get("role") == "user":
        for c in o["message"].get("content", []):
            if c.get("type") == "text" and c.get("text", "").strip():
                name = c["text"].strip()[:40]
                break
        break
out = []
for line in lines:
    if not line.strip():
        continue
    try:
        o = json.loads(line)
    except Exception:
        out.append(line)
        continue
    if o.get("type") == "session_info" and o.get("name") == "P19-chained-rename" and name:
        o["name"] = name
    out.append(json.dumps(o, ensure_ascii=False))
open(f, "w").write("\n".join(out) + "\n")
print("RESTORED:", name)
