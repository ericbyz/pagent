import json

for line in open("/tmp/gm.json"):
    line = line.strip()
    if not line.startswith("{"):
        continue
    o = json.loads(line)
    if o.get("type") == "response":
        d = o.get("data")
        print("data type:", type(d).__name__)
        if isinstance(d, dict):
            print("keys:", list(d.keys())[:8])
            m = d.get("messages")
            if isinstance(m, list):
                print("messages:", len(m))
                if m:
                    print("first:", json.dumps(m[0])[:200])
        elif isinstance(d, list):
            print("len:", len(d))
            if d:
                print("first:", json.dumps(d[0])[:200])
        break
