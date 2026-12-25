#!/bin/sh
# Runs as root before the pagent service starts (systemd "+" prefix).
# Self-heals the data tree ownership: the TOS App Center installer may leave
# /usr/local/pagent/data root-owned, so the service user cannot read its
# config or write its state. Must stay FAST (TimeoutStartSec=60): chown of
# the app's own data tree only — no recursive ACL walks over user shares
# (share access goes through the delegated TOS session instead).
# Never fails the start: permission problems degrade to service errors.
chown -R pagent:pagent /usr/local/pagent/data 2>/dev/null || true
chmod 644 /usr/local/pagent/data/config.json 2>/dev/null || true
chmod 755 /usr/local/pagent/data 2>/dev/null || true
# The TCP service has no socket. Never chown the shared TOS API directory.
if [ "${PAGENT_SOCK:-}" != off ]; then
    rm -f /var/api/pagent.sock 2>/dev/null || true
fi
exit 0
