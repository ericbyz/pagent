#!/bin/bash
# M2 chat end-to-end verification on the TNAS. Idempotent. Log: /tmp/m2-chat.log
exec > /tmp/m2-chat.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -2
sleep 2
echo "SERVICE: $(systemctl is-active pagent)"

pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

echo "PUT_MODELS:"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"base_url":"http://127.0.0.1:8099/v1","api_key":"stub-key","model":"stub-chat"}'
echo
echo "PI_MODELS_JSON: $(head -3 /var/lib/pagent/pi-home/models.json 2>/dev/null || echo MISSING)"

# collect SSE in the background, then prompt
timeout 25 curl -sN http://127.0.0.1:18260/api/chat/events >/tmp/sse.log 2>/dev/null &
SSE_PID=$!
sleep 3
echo "PROMPT:"
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' \
  -d '{"message":"Say hello and confirm you are working."}'
echo
wait $SSE_PID

echo "SSE_STATS:"
echo "  lines=$(wc -l < /tmp/sse.log)"
echo "  text_deltas=$(grep -c text_delta /tmp/sse.log || true)"
echo "  settled=$(grep -c agent_settled /tmp/sse.log || true)"
echo "  stub_text_seen=$(grep -c 'Hello from the stub model' /tmp/sse.log || true)"

echo "HISTORY:"
curl -s http://127.0.0.1:18260/api/chat/history | head -c 600
echo
echo "CHAT_E2E_DONE"
