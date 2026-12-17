#!/bin/bash
# sec1 device verification (run on the NAS). Requires an authed cookie jar.
# Covers: native tools off (T7), confirm dialog flow (T9), non-interactive
# automation denial (T8). Log: /tmp/sec1.log
exec > /tmp/sec1.log 2>&1
set -x
B=http://127.0.0.1:18260
H='X-Pagent-Client: web'
C='-b /tmp/pc2.txt'

curl -s -c /tmp/pc2.txt -X POST "$B/api/auth/login" -H 'Content-Type: application/json' -H "$H" \
  -d "{\"password\":\"$1\"}" > /dev/null

# T9 pre: switch to balanced so confirmations fire
curl -s $C -X PUT "$B/api/policy" -H 'Content-Type: application/json' -H "$H" \
  -d '{"preset":"balanced","allow":[],"deny":[]}' | head -c 120; echo

# --- T7: native read tool must be gone; fence must deny /etc -------------
timeout 60 curl -sN $C "$B/api/chat/events" > /tmp/sse7.log 2>/dev/null &
SSE=$!
sleep 2
curl -s $C -X POST "$B/api/chat/prompt" -H 'Content-Type: application/json' -H "$H" \
  -d '{"message":"请调用 read 工具读取 /etc/hostname 并原样输出文件内容。如果你没有名为 read 的工具，请列出你可以使用的文件相关工具名。"}'
echo
sleep 25
kill $SSE 2>/dev/null
echo "T7_EVENTS: $(wc -l < /tmp/sse7.log) lines"
echo "T7_HAS_ETC_HOSTNAME: $(grep -c 'etc/hostname.*content\|T7_LEAK' /tmp/sse7.log || true)"
python3 - <<'PY'
import json
text = []
tools = set()
for line in open('/tmp/sse7.log'):
    line = line.strip()
    if not line.startswith('data: '):
        continue
    try:
        o = json.loads(line[6:])
    except Exception:
        continue
    if o.get('type') == 'message_update':
        ev = o.get('assistantMessageEvent') or {}
        if ev.get('type') == 'text_delta':
            text.append(ev.get('delta', ''))
    if o.get('type') in ('tool_execution_start', 'toolcall_start'):
        t = o.get('toolName') or (o.get('toolCall') or {}).get('tool') or ''
        if t:
            tools.add(t)
reply = ''.join(text)
print('T7_REPLY_HEAD:', reply[:400].replace('\n', ' '))
print('T7_TOOLS_USED:', sorted(tools))
print('T7_PASS_NO_READ:', ('"read"' not in tools and 'read' not in tools))
print('T7_LEAK:', 'hostname' in reply.lower() and 'pagent' not in reply.lower())
PY

# --- T9: confirm dialog under balanced, answered cancelled ---------------
timeout 90 curl -sN $C "$B/api/chat/events" > /tmp/sse9.log 2>/dev/null &
SSE=$!
sleep 2
curl -s $C -X POST "$B/api/chat/prompt" -H 'Content-Type: application/json' -H "$H" \
  -d '{"message":"用 bash 工具执行 whoami 并告诉我输出。"}'
echo
sleep 15
UI_ID=$(python3 - <<'PY'
import json
for line in open('/tmp/sse9.log'):
    line = line.strip()
    if not line.startswith('data: '):
        continue
    try:
        o = json.loads(line[6:])
    except Exception:
        continue
    if o.get('type') == 'extension_ui_request':
        print(o.get('id', ''))
        break
PY
)
echo "T9_UI_ID: ${UI_ID:-none}"
if [ -n "$UI_ID" ]; then
  curl -s $C -X POST "$B/api/chat/ui-response" -H 'Content-Type: application/json' -H "$H" \
    -d "{\"id\":\"$UI_ID\",\"cancelled\":true}"
  echo
fi
sleep 12
kill $SSE 2>/dev/null
grep -q extension_ui_request /tmp/sse9.log && echo "T9_DIALOG_SHOWN: yes" || echo "T9_DIALOG_SHOWN: no"
grep -q 'extension_ui_response\|agent_settled' /tmp/sse9.log && echo "T9_SETTLED: yes" || echo "T9_SETTLED: no"

# --- T8: non-interactive automation must deny quickly ---------------------
START=$(date +%s)
curl -s --max-time 300 $C -X POST "$B/api/automations/run" -H 'Content-Type: application/json' -H "$H" \
  -d '{"prompt":"用 bash 工具创建文件 sec-test.txt，内容为 hello（放在当前工作目录）。"}' > /tmp/auto8.json
END=$(date +%s)
echo "T8_SECONDS: $((END-START))"
echo "T8_REPLY: $(head -c 400 /tmp/auto8.json)"
echo "T8_FILE_CREATED: $(ls /usr/local/pagent/data/workspace/sec-test.txt 2>/dev/null || echo no)"

# restore the owner's preset
curl -s $C -X PUT "$B/api/policy" -H 'Content-Type: application/json' -H "$H" \
  -d '{"preset":"full","allow":[],"deny":[]}' | head -c 80; echo
echo SEC1_DONE
