#!/bin/bash
# Real-model chat test through the host chain. Log: /tmp/chat-real.log
exec > /tmp/chat-real.log 2>&1
set -x

timeout 60 curl -sN http://127.0.0.1:18260/api/chat/events > /tmp/sse-real.log 2>/dev/null &
sleep 3
curl -s -X POST http://127.0.0.1:18260/api/chat/prompt -H 'Content-Type: application/json' \
  -d '{"message":"用一句话介绍你自己"}'
echo; sleep 15
echo "EVENT_TYPES:"
grep -oE '"assistantMessageEvent":\{"type":"[a-z_]+"' /tmp/sse-real.log | sort | uniq -c
echo "ERROR_EVENTS:"
grep -oE '"error":"[^"]*"' /tmp/sse-real.log | head -3
grep -oE '"reason":"[^"]*"' /tmp/sse-real.log | head -3
echo "SETTLED: $(grep -c agent_settled /tmp/sse-real.log || true)"
kill %1 2>/dev/null
echo "REAL_CHAT_DONE"
