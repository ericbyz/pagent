#!/bin/bash
# Device-side M2 e2e verification. Idempotent. Logs to /tmp/m2-setup.log.
exec > /tmp/m2-setup.log 2>&1
set -x
if [ -f /home/qaq/stub-llm-linux-x64 ]; then
    chmod 755 /home/qaq/stub-llm-linux-x64
    mv -f /home/qaq/stub-llm-linux-x64 /usr/local/bin/stub-llm
fi
pkill -f stub-llm 2>/dev/null || true
nohup /usr/local/bin/stub-llm -port 8099 >/tmp/stub.log 2>&1 &
sleep 1

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -3
sleep 2
echo "SERVICE: $(systemctl is-active pagent)"
curl -s http://127.0.0.1:18260/api/version; echo

echo "PUT_MODELS:"
curl -s -X PUT http://127.0.0.1:18260/api/models -H 'Content-Type: application/json' \
  -d '{"base_url":"http://127.0.0.1:8099/v1","api_key":"stub-key","model":"stub-chat"}'
echo
echo "PI_MODELS_JSON:"
head -10 /var/lib/pagent/pi-home/models.json 2>/dev/null || echo MISSING
echo "SETUP_DONE"
