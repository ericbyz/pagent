#!/bin/bash
# Semantic search + session rename e2e. Log: /tmp/search-e2e.log
exec > /tmp/search-e2e.log 2>&1
set -x

echo "== fixtures =="
mkdir -p /var/lib/pagent/workspace/docs
cat > /var/lib/pagent/workspace/docs/backup.md <<'MD'
# 备份策略说明
本机的自动备份每天凌晨两点执行，保留最近 30 天的快照，超过 30 天的版本会被清理。
增量备份基于文件指纹（大小与修改时间），重复内容不占额外空间。
MD
cat > /var/lib/pagent/workspace/docs/network.md <<'MD'
# 网络配置
设备默认使用 DHCP 获取地址；也可以在控制台配置静态 IP、网关与 DNS。
端口转发规则保存在防火墙配置中，重启后仍然生效。
MD
chown -R pagent:pagent /var/lib/pagent/workspace

echo "== embed config =="
curl -s -X PUT http://127.0.0.1:18260/api/embed -H 'Content-Type: application/json' \
  -d '{"base_url":"http://127.0.0.1:8099/v1","api_key":"stub","model":"stub-embed"}'
echo; curl -s http://127.0.0.1:18260/api/embed

echo "== wait for index =="
sleep 8
curl -s http://127.0.0.1:18260/api/search/status

echo "== search backup topic (should rank backup.md first) =="
curl -s "http://127.0.0.1:18260/api/search?q=%E5%A4%87%E4%BB%BD%E4%BF%9D%E7%95%99%E5%A4%A9%E6%95%B0&limit=5" | python3 -m json.tool 2>/dev/null | head -20

echo "== search network topic (should rank network.md first) =="
curl -s "http://127.0.0.1:18260/api/search?q=%E9%9D%99%E6%80%81IP%E7%AB%AF%E5%8F%A3%E8%BD%AC%E5%8F%91&limit=5" | python3 -c "
import json,sys
d=json.load(sys.stdin)
for h in d[:3]: print(round(h['score'],3), h['path'])
" 2>/dev/null

echo "== rename current session =="
curl -s -X POST http://127.0.0.1:18260/api/chat/session/rename -H 'Content-Type: application/json' \
  -d '{"name":"我的测试会话"}'
echo
sleep 1
curl -s http://127.0.0.1:18260/api/chat/sessions | python3 -c "
import json,sys
d=json.load(sys.stdin)
for s in d[:3]: print('TITLE:', s['title'][:40], 'current=', s['current'])
"

echo "SEARCH_E2E_DONE"
