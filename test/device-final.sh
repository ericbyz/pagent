#!/bin/bash
# Final full regression over every delivered feature. Log: /tmp/final.log
exec > /tmp/final.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -2
sleep 3
echo "R0_SERVICE: $(systemctl is-active pagent)"

pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

# R1 version + new UI asset
curl -s http://127.0.0.1:18260/api/version
echo
echo "R1_UI: $(curl -s http://127.0.0.1:18260/ | /usr/bin/grep -oE 'index-[A-Za-z0-9_-]+\.js' | head -1)"

# R2 model config (multi-provider shape)
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"Main","base_url":"http://127.0.0.1:8099/v1","api_key":"k1","api":"openai-completions","model":"stub-chat","context":32000},{"name":"Backup","base_url":"http://127.0.0.1:8099/v1","api_key":"k2","api":"openai-completions","model":"backup-chat","context":32000}],"active":0}'
echo

# R3 chat streaming through pi
timeout 20 curl -sN http://127.0.0.1:18260/api/chat/events >/tmp/sse.log 2>/dev/null &
sleep 3
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' -d '{"message":"hello"}'
echo; sleep 6
echo "R3_DELTAS: $(grep -c text_delta /tmp/sse.log || true)  SETTLED: $(grep -c agent_settled /tmp/sse.log || true)"
kill %1 2>/dev/null

# R4 live model switch (pi set_model)
echo "R4_SET_MODEL: $(curl -s -X POST http://127.0.0.1:18260/api/chat/model -H 'Content-Type: application/json' -d '{"model":"pagent-1/backup-chat"}')"
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' -d '{"message":"again"}' >/dev/null
sleep 4
echo "R4_MODELS_LIST: $(curl -s http://127.0.0.1:18260/api/chat/models | head -c 200)"

# R5 sessions
echo "R5_SESSIONS: $(curl -s http://127.0.0.1:18260/api/chat/sessions | python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')"

# R6 fs: list/read/write/download/search
mkdir -p /var/lib/pagent/workspace/final
chown pagent:pagent /var/lib/pagent/workspace/final
echo "the quick brown fox" > /var/lib/pagent/workspace/final/fox.txt
echo "R6_WRITE: $(curl -s -X POST http://127.0.0.1:18260/api/fs/write -H 'Content-Type: application/json' -d '{"path":"/var/lib/pagent/workspace/final/w.txt","content":"written","overwrite":true}')"
echo "R6_READ: $(curl -s "http://127.0.0.1:18260/api/fs/read?path=/var/lib/pagent/workspace/final/fox.txt")"
echo "R6_SEARCH: $(curl -s "http://127.0.0.1:18260/api/fs/search?path=/var/lib/pagent/workspace&query=quick" | head -c 150)"
curl -s "http://127.0.0.1:18260/api/fs/download?path=/var/lib/pagent/workspace/final/fox.txt" -o /tmp/dl.bin
echo "R6_DOWNLOAD: $(cat /tmp/dl.bin)"
echo "R6_FENCE: $(curl -s -X POST http://127.0.0.1:18260/api/fs/write -H 'Content-Type: application/json' -d '{"path":"/etc/pwned","content":"x"}' | head -c 80)"
rm -f /etc/pwned

# R7 skills: list / install zip / remove
echo "R7_SKILLS_COUNT: $(curl -s http://127.0.0.1:18260/api/skills | python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')"
python3 - <<'PYEOF'
import zipfile, os, tempfile
p = "/tmp/demo-skill.zip"
with zipfile.ZipFile(p, "w") as z:
    z.writestr("SKILL.md", "---\nname: demo-install\ndescription: zip install test\n---\nbody")
print("ZIP_READY", os.path.getsize(p))
PYEOF
curl -s -X POST http://127.0.0.1:18260/api/skills -F "file=@/tmp/demo-skill.zip"
echo
echo "R7_AFTER_INSTALL: $(curl -s http://127.0.0.1:18260/api/skills | python3 -c 'import json,sys;print([s["name"] for s in json.load(sys.stdin) if s["name"]=="demo-install"])')"

# R8 policy hot-swap
curl -s -X PUT http://127.0.0.1:18260/api/policy -H 'Content-Type: application/json' -d '{"preset":"read-only"}' >/dev/null
echo "R8_READONLY_BASH: $(curl -s -X POST http://127.0.0.1:18260/api/bridge/policy -H 'Content-Type: application/json' -d '{"tool":"bash"}')"
curl -s -X PUT http://127.0.0.1:18260/api/policy -H 'Content-Type: application/json' -d '{"preset":"balanced"}' >/dev/null
echo "R8_BALANCED_BASH: $(curl -s -X POST http://127.0.0.1:18260/api/bridge/policy -H 'Content-Type: application/json' -d '{"tool":"bash"}')"

# R9 TOS bridge
curl -s -X PUT http://127.0.0.1:18260/api/tos/config -H 'Content-Type: application/json' \
  -d '{"enabled":true,"base_url":"http://127.0.0.1:8181","username":"qaq","password":"Admin123"}' >/dev/null
echo "R9_TOS_APPS: $(curl -s -X POST http://127.0.0.1:18260/api/tos/get -H 'Content-Type: application/json' -d '{"path":"/v2/app/list"}' | head -c 60)"

echo "FINAL_DONE"
