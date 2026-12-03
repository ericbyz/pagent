#!/bin/bash
# Models UI e2e: presets, edit-row flow, persistence. Log: /tmp/mui.log
exec > /tmp/mui.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -1
sleep 3
echo "SERVICE: $(systemctl is-active pagent)"

pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

echo "Wipe config first:"
rm -f /var/lib/pagent/models.cfg.json
systemctl restart pagent
sleep 2

echo "STEP1_EMPTY:"
curl -s http://127.0.0.1:18260/api/models
echo
echo "STEP2_ADD_FROM_PRESET (deepseek preset, key missing):"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"DeepSeek","base_url":"https://api.deepseek.com/v1","api":"openai-completions","model":"deepseek-chat","context":0}],"active":0}'
echo
echo "STEP3_ADD_SECOND (ollama preset + key):"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"DeepSeek","base_url":"https://api.deepseek.com/v1","api":"openai-completions","model":"deepseek-chat","context":0},{"name":"Local Ollama","base_url":"http://127.0.0.1:11434/v1","api_key":"k2","api":"openai-completions","model":"qwen3:32b","context":0}],"active":1}'
echo
echo "STEP4_READBACK (2 providers, active=1, deepseek key_set must be false):"
curl -s http://127.0.0.1:18260/api/models
echo
echo "STEP5_INVALID_REJECTED (missing base_url):"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"bad","model":"m"}],"active":0}'
echo
echo "STEP6_CHAT_STILL_WORKS (active=ollama→stub 404 expected, just queued):"
timeout 12 curl -sN http://127.0.0.1:18260/api/chat/events >/tmp/sse2.log 2>/dev/null &
sleep 2
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' -d '{"message":"hi"}'
echo; sleep 5
echo "R_EVENTS: $(grep -cE 'text_delta|error' /tmp/sse2.log || true) lines=$(wc -l < /tmp/sse2.log)"
kill %1 2>/dev/null
echo "MUI_DONE"
