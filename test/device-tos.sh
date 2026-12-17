#!/bin/bash
# TOS bridge e2e: real TOS on-device login + whitelisted reads.
# Credentials come from the environment (SEC-7: never commit them).
: "${TOS_USER:?set TOS_USER}"
: "${TOS_PASS:?set TOS_PASS}"
exec > /tmp/tos-e2e.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -2
sleep 3
echo "SERVICE: $(systemctl is-active pagent)"

echo "PUT_TOS_CONFIG:"
curl -s -X PUT http://127.0.0.1:18260/api/tos/config -H 'Content-Type: application/json' \
  -d "{\"enabled\":true,\"base_url\":\"http://127.0.0.1:8181\",\"username\":\"$TOS_USER\",\"password\":\"$TOS_PASS\"}"
echo

echo "GET_CONFIG (password must not echo):"
curl -s http://127.0.0.1:18260/api/tos/config
echo

echo "TOS_APPS:"
curl -s -X POST http://127.0.0.1:18260/api/tos/get -H 'Content-Type: application/json' -d '{"path":"/v2/app/list"}' | head -c 300
echo
echo "TOS_STORAGE:"
curl -s -X POST http://127.0.0.1:18260/api/tos/get -H 'Content-Type: application/json' -d '{"path":"/v2/storage/list/volume"}' | head -c 300
echo
echo "TOS_FORBIDDEN_PATH:"
curl -s -X POST http://127.0.0.1:18260/api/tos/get -H 'Content-Type: application/json' -d '{"path":"/v2/user/manage"}' | head -c 150
echo
echo "TOS_E2E_DONE"
