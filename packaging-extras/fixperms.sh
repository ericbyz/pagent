#!/bin/sh
# Runs as root before the pagent service starts (systemd "+" prefix).
# Self-heals whatever the install environment broke:
#   1. data tree ownership (App Center may leave it root-owned)
#   2. read access to the library roots the user picked in the Files page —
#      shares live on TOS-managed volumes the "pagent" system user cannot
#      traverse by default, so the user's folder selection doubles as the
#      read grant (scoped to exactly those folders)
# Never fails the start: permission problems degrade to service errors.
chown -R pagent:pagent /usr/local/pagent/data 2>/dev/null || true
chmod 644 /usr/local/pagent/data/config.json 2>/dev/null || true
chmod 755 /usr/local/pagent/data 2>/dev/null || true

# traverse grant on the parent volume, read grant inside each selected share
LIB=/usr/local/pagent/data/library.json
if [ -f "$LIB" ]; then
    # library.json is {"roots":["/Volume1/x", ...]} — pull the quoted paths
    for d in $(grep -o '"/[^"]*"' "$LIB" 2>/dev/null | tr -d '"'); do
        parent=${d%/*}
        [ -n "$parent" ] && setfacl -m u:pagent:x "$parent" 2>/dev/null || true
        setfacl -R -m u:pagent:rX "$d" 2>/dev/null || true
    done
fi
exit 0
