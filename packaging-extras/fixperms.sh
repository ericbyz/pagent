#!/bin/sh
# Runs as root before the pagent service starts (systemd "+" prefix).
# The TOS App Center installer may leave the data tree root-owned; the
# service user then cannot read its config or write its state. Self-heal
# on every start instead of depending on maintainer-script chown.
# Never fails the start: permission problems degrade to service errors.
chown -R pagent:pagent /usr/local/pagent/data 2>/dev/null || true
chmod 644 /usr/local/pagent/data/config.json 2>/dev/null || true
chmod 755 /usr/local/pagent/data 2>/dev/null || true
exit 0
