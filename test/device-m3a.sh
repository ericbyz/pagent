#!/bin/bash
# M3-A e2e: install new deb, verify NAS tools + skills + policy via HTTP.
exec > /tmp/m3a.log 2>&1
set -x

dpkg -i /home/qaq/pagent_x86_64.deb 2>&1 | tail -2
sleep 3
echo "SERVICE: $(systemctl is-active pagent)"

# seed a tree the agent can touch (inside the ro root)
mkdir -p /var/lib/pagent/workspace/demo
echo "meeting notes: budget 42" > /var/lib/pagent/workspace/demo/notes.txt

# fence check: /Volume1 should be browsable (ro default via fs_roots config
# is empty here, so only workdir is fenced — list workdir instead)
echo "FS_LIST:"
curl -s -X POST http://127.0.0.1:18260/api/fs/list -H 'Content-Type: application/json' -d '{"path":"/var/lib/pagent/workspace/demo"}'
echo
echo "FS_READ:"
curl -s "http://127.0.0.1:18260/api/fs/read?path=/var/lib/pagent/workspace/demo/notes.txt"
echo
echo "FS_UNFENCED:"
curl -s -X POST http://127.0.0.1:18260/api/fs/list -H 'Content-Type: application/json' -d '{"path":"/etc"}' | head -c 120
echo
echo "POLICY_REMOVE:"
curl -s -X POST http://127.0.0.1:18260/api/bridge/policy -H 'Content-Type: application/json' -d '{"tool":"pagent_fs_remove","input":{"path":"/var/lib/pagent/workspace/demo/notes.txt"}}'
echo
echo "POLICY_LIST:"
curl -s -X POST http://127.0.0.1:18260/api/bridge/policy -H 'Content-Type: application/json' -d '{"tool":"pagent_fs_list","input":{"path":"/var/lib/pagent/workspace"}}'
echo

echo "SKILLS:"
curl -s http://127.0.0.1:18260/api/skills | head -c 400
echo
echo "PI_SETTINGS:"
cat /var/lib/pagent/pi-home/settings.json 2>/dev/null || echo MISSING
echo "M3A_DONE"
