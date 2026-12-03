#!/bin/bash
# Self-test: add-model flow (HTTP level, as the UI would) + stop behavior.
exec > /tmp/stopfix.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -1
sleep 3
echo "SERVICE: $(systemctl is-active pagent)"

pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

# wipe test leftovers, start clean
rm -f /var/lib/pagent/models.cfg.json
systemctl restart pagent
sleep 2

echo "STEP1_GET_EMPTY:"
curl -s http://127.0.0.1:18260/api/models
echo
echo "STEP2_ADD_PROVIDER (as UI does):"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"MyModel","base_url":"http://127.0.0.1:8099/v1","api_key":"sk-test","api":"openai-completions","model":"stub-chat","context":32000}],"active":0}'
echo
echo "STEP3_READBACK:"
curl -s http://127.0.0.1:18260/api/models
echo
echo "STEP4_PROMPT_NOW:"
timeout 20 curl -sN http://127.0.0.1:18260/api/chat/events >/tmp/sse.log 2>/dev/null &
sleep 3
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' -d '{"message":"say hi"}'
echo; sleep 5
echo "STEP5_ABORT:"
curl -s -X POST http://127.0.0.1:18260/api/chat/abort
echo; sleep 2
echo "ABORT_SETTLED: $(grep -c agent_settled /tmp/sse.log || true)"
kill %1 2>/dev/null
echo "STEP6_ADD_SECOND_PROVIDER_AND_SWITCH:"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"MyModel","base_url":"http://127.0.0.1:8099/v1","api_key":"sk-test","api":"openai-completions","model":"stub-chat","context":32000},{"name":"Backup","base_url":"http://127.0.0.1:8099/v1","api_key":"sk2","api":"openai-completions","model":"backup-model","context":32000}],"active":0}'
echo
curl -s http://127.0.0.1:18260/api/chat/models
echo
echo "STOPFIX_DONE"
