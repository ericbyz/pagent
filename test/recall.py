"""Run locally on the NAS. Log only aggregate retrieval metrics."""
import json
import re
import sqlite3
import statistics
import time
from urllib.parse import urlencode
from urllib.request import urlopen

base = "http://127.0.0.1:18260/api/"
with urlopen(base + "embed") as response:
    if json.load(response)["base_url"] != "http://127.0.0.1:18261/v1":
        raise SystemExit("Expected the local embedding service")

db = sqlite3.connect("file:/usr/local/pagent/data/search.db?mode=ro", uri=True)
rows = db.execute("""
    SELECT c.path,c.pos,c.text FROM chunks c JOIN files f ON f.path=c.path
    WHERE f.kind='document' AND length(c.text)>60
    ORDER BY c.id LIMIT 1000
""").fetchall()
samples = {}
for path, pos, text in rows:
    if path in samples:
        continue
    for term in re.findall(r"[\u4e00-\u9fff]{8,14}|[a-zA-Z]{8,18}", text)[:5]:
        count = db.execute("SELECT count(*) FROM chunks WHERE instr(lower(text),lower(?))>0",
                           (term,)).fetchone()[0]
        if count == 1:
            samples[path] = (term, pos+1)
            break
    if len(samples) >= 10:
        break
db.close()
if not samples:
    raise SystemExit("No distinctive phrases yet")

elapsed = []
correct = 0
for path, (term, part) in samples.items():
    start = time.monotonic()
    with urlopen(base + "search?" + urlencode({"q": term, "limit": 3}), timeout=30) as response:
        hits = json.load(response)
    elapsed.append(time.monotonic() - start)
    if hits and hits[0]["path"] == path and hits[0].get("part") == part:
        correct += 1
print(json.dumps({"tested": len(samples), "top1_path_and_part": correct,
                  "median_seconds": round(statistics.median(elapsed), 3)}))
raise SystemExit(int(correct != len(samples)))
