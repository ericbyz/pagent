#!/bin/bash
# M3-B self-test: multi-session + search + regression. Log: /tmp/m3b.log
exec > /tmp/m3b.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -2
sleep 3
echo "SERVICE: $(systemctl is-active pagent)"

pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"stub","base_url":"http://127.0.0.1:8099/v1","api_key":"k","model":"stub-chat","context":32000}],"active":0}'
echo

# seed searchable content
mkdir -p /var/lib/pagent/workspace/demo
echo "meeting notes: budget 42" > /var/lib/pagent/workspace/demo/notes.txt

# --- conversation 1 ---
timeout 20 curl -sN http://127.0.0.1:18260/api/chat/events >/tmp/sse1.log 2>/dev/null &
sleep 3
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' \
  -d '{"message":"first conversation, please remember the number seven"}'
echo; sleep 6
kill %1 2>/dev/null

echo "SESSIONS_AFTER_C1:"
curl -s http://127.0.0.1:18260/api/chat/sessions
echo

# --- conversation 2 ---
curl -s -X POST http://127.0.0.1:18260/api/chat/new
timeout 20 curl -sN http://127.0.0.1:18260/api/chat/events >/tmp/sse2.log 2>/dev/null &
sleep 3
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' \
  -d '{"message":"second conversation, unrelated"}'
echo; sleep 6
kill %1 2>/dev/null

echo "SESSIONS_AFTER_C2:"
curl -s http://127.0.0.1:18260/api/chat/sessions
echo

# --- switch back to conversation 1 ---
P1=$(curl -s http://127.0.0.1:18260/api/chat/sessions | python3 -c "import json,sys;d=json.load(sys.stdin);print(d[-1]['path'] if len(d)>1 else '')")
echo "SWITCH_TO: $P1"
curl -s -X POST http://127.0.0.1:18260/api/chat/session/switch -H 'Content-Type: application/json' -d "{\"path\":\"$P1\"}"
echo; sleep 2
echo "HISTORY_AFTER_SWITCH (expect 'seven' present):"
curl -s http://127.0.0.1:18260/api/chat/history | /usr/bin/grep -c "seven" || true
echo "SESSIONS_CURRENT:"
curl -s http://127.0.0.1:18260/api/chat/sessions | python3 -c "import json,sys;d=json.load(sys.stdin);print([(x['title'][:20],x['current']) for x in d])"

# --- fs search ---
echo "FS_SEARCH:"
curl -s "http://127.0.0.1:18260/api/fs/search?path=/var/lib/pagent/workspace&query=budget"
echo

# --- new UI assets ---
echo "UI_ASSET: $(curl -s http://127.0.0.1:18260/ | /usr/bin/grep -oE 'index-[A-Za-z0-9_-]+\.js' | head -1)"
echo "M3B_DONE"
