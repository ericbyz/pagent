"""Repair a session file broken by a null-parented session_info entry:
truncate the stray branch, then append a properly chained rename entry.
Run as root on the NAS: python3 repair_renamed_session.py <file> <name>
"""
import json
import os
import secrets
import sys

path, name = sys.argv[1], sys.argv[2]

lines = open(path).read().splitlines()

# find the first null-parent session_info (the corruption marker)
cut = None
for i, line in enumerate(lines):
    if not line.startswith("{"):
        continue
    try:
        o = json.loads(line)
    except Exception:
        continue
    if o.get("type") == "session_info" and o.get("parentId") is None:
        cut = i
        break

if cut is None:
    print("no corrupt entry found; nothing to do")
    sys.exit(0)

kept = lines[:cut]
# drop everything after the marker: pi appended its switch artifacts there
while kept and not kept[-1].strip():
    kept.pop()

parent = ""
for line in reversed(kept):
    if not line.startswith("{"):
        continue
    try:
        o = json.loads(line)
    except Exception:
        continue
    if o.get("type") != "session" and o.get("id"):
        parent = o["id"]
        break

if not parent:
    print("no entry id found to chain to; aborting")
    sys.exit(1)

entry = json.dumps({
    "type": "session_info",
    "id": secrets.token_hex(4),
    "parentId": parent,
    "timestamp": "2026-12-17T00:00:00.000Z",
    "name": name,
})

with open(path, "w") as f:
    f.write("\n".join(kept) + "\n" + entry + "\n")
print(f"repaired: kept {len(kept)} lines, chained rename to {parent}")
