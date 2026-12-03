#!/bin/bash
# Automations e2e: task creation, scheduler trigger, run-now. Log: /tmp/auto.log
exec > /tmp/auto.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -2
sleep 3
echo "SERVICE: $(systemctl is-active pagent)"

pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"providers":[{"name":"Main","base_url":"http://127.0.0.1:8099/v1","api_key":"k","api":"openai-completions","model":"stub-chat","context":32000}],"active":0}'
echo

echo "CREATE_TASK (1-minute interval):"
curl -s -X PUT http://127.0.0.1:18260/api/automations -H 'Content-Type: application/json' \
  -d '{"tasks":[{"id":"t1","name":"auto-greet","interval_m":1,"prompt":"say hello from automation","enabled":true}]}'
echo
echo "WAIT_FOR_SCHEDULER_TICK..."
sleep 70
echo "TASK_STATE:"
curl -s http://127.0.0.1:18260/api/automations
echo
echo "RUN_NOW:"
curl -s -X POST http://127.0.0.1:18260/api/automations/run -H 'Content-Type: application/json' -d '{"prompt":"run-now check"}' | head -c 200
echo
echo "AUTOMATION_DONE"
