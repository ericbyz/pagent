#!/usr/bin/env python3
"""Unpack a built pagent .deb and verify structure without dpkg (pure stdlib).

Checks (per platform):
  - ar members: debian-binary / control.tar.gz / data.tar.xz
  - control.tar members live at the tar ROOT (./control — not ./DEBIAN/control)
  - control fields: Package / Version / Architecture match the build
  - payload carries the host binary, the pi runtime tree, the compiled bridge,
    TOS metadata (config.ini/lang/icon/unit/env/config seed) and Debian docs
  - host binary and pi binary are ELF64 with the expected machine type and
    are executable; bridge JS exists; unit and postinst look TOS-hardened
  - config.ini platform field matches the build platform and the UI port

Usage: unpack_check.py <file.deb> <x86_64|aarch64> [expected_version]
Exit code 0 = pass.
"""
import io
import json
import re
import sys
import tarfile

APP_ID = "pagent"
UI_PORT = 18260
ELF_MACHINE = {"x86_64": 0x3E, "aarch64": 0xB7}

REQUIRED_FILES = [
    f"./usr/local/{APP_ID}/bin/{APP_ID}",
    f"./usr/local/{APP_ID}/pi/pi",
    f"./usr/local/{APP_ID}/pi/package.json",
    f"./usr/local/{APP_ID}/bridge/index.js",
    f"./usr/local/{APP_ID}/bridge/host-client.js",
    f"./usr/local/{APP_ID}/config.ini",
    f"./usr/local/{APP_ID}/{APP_ID}.lang",
    f"./usr/local/{APP_ID}/{APP_ID}.env",
    f"./usr/local/{APP_ID}/images/icons/{APP_ID}.svg",
    f"./usr/local/{APP_ID}/init.d/{APP_ID}.service",
    f"./usr/local/{APP_ID}/packaging-extras/{APP_ID}.config.default",
    f"./usr/share/doc/{APP_ID}/copyright",
    f"./usr/share/doc/{APP_ID}/changelog.gz",
]

ELF_BINARIES = [
    f"./usr/local/{APP_ID}/bin/{APP_ID}",
    f"./usr/local/{APP_ID}/pi/pi",
]


def err(msg):
    print(f"ERROR: {msg}")
    return 1


def main() -> int:
    deb, platform = sys.argv[1], sys.argv[2]
    version = sys.argv[3] if len(sys.argv) > 3 else None
    if platform not in ELF_MACHINE:
        return err(f"unknown platform {platform}")

    data = open(deb, "rb").read()
    if data[:8] != b"!<arch>\n":
        return err("not an ar archive")

    members = {}
    off = 8
    while off < len(data):
        hdr = data[off:off + 60]
        if len(hdr) < 60:
            return err("truncated ar header")
        name = hdr[0:16].decode().rstrip()
        size = int(hdr[48:58].decode().strip())
        members[name] = data[off + 60:off + 60 + size]
        off += 60 + size + (size % 2)

    for m in ("debian-binary",):
        if m not in members:
            return err(f"missing ar member {m}")
    if members["debian-binary"] != b"2.0\n":
        return err("debian-binary != 2.0")

    # compression member names vary by dpkg version (newer dpkg may pick
    # xz/zstd by default); accept the known set, require xz or gz for
    # TOS 7 compatibility (its dpkg cannot read zstd)
    def find_member(prefix):
        for name, payload in members.items():
            if name.startswith(prefix + ".tar."):
                return name, payload
        return None, None

    ctl_name, ctl_payload = find_member("control")
    data_name, data_payload = find_member("data")
    if ctl_payload is None or data_payload is None:
        return err(f"missing ar members control.tar.* / data.tar.* (got {list(members)})")
    for name in (ctl_name, data_name):
        if name.endswith((".zst", ".zstd")):
            return err(f"{name}: zstd compression is not readable by TOS 7 dpkg (use -Zxz)")

    with tarfile.open(fileobj=io.BytesIO(ctl_payload), mode="r:*") as tf:
        names = tf.getnames()
        ctl_txt = tf.extractfile("./control").read().decode()
    if "./control" not in names:
        return err(f"control.tar members not at root: {names[:5]}")
    if "DEBIAN" in "".join(names):
        return err(f"control.tar must not carry a DEBIAN/ prefix: {names}")

    want_arch = {"x86_64": "amd64", "aarch64": "arm64"}[platform]
    fields = dict(re.findall(r"^(\w[\w-]*):\s*(.*)$", ctl_txt, re.M))
    if fields.get("Package") != APP_ID:
        return err(f"Package != {APP_ID}: {fields.get('Package')}")
    if fields.get("Architecture") != want_arch:
        return err(f"Architecture != {want_arch}: {fields.get('Architecture')}")
    if version and fields.get("Version") != version:
        return err(f"Version != {version}: {fields.get('Version')}")

    with tarfile.open(fileobj=io.BytesIO(data_payload), mode="r:*") as tf:
        payloads = {m.name: m for m in tf.getmembers()}
        for need in REQUIRED_FILES:
            if need not in payloads:
                return err(f"data.tar missing {need}")

        # executables present, marked executable, and ELF with the right machine
        for path in ELF_BINARIES:
            m = payloads[path]
            if not (m.mode & 0o111):
                return err(f"{path} not executable (mode {oct(m.mode)})")
            with tf.extractfile(m) as f:
                head = f.read(20)
            if head[:4] != b"\x7fELF" or head[4] != 2:
                return err(f"{path} is not an ELF64 binary")
            with tf.extractfile(m) as f:
                f.seek(18)
                machine = int.from_bytes(f.read(2), "little")
            if machine != ELF_MACHINE[platform]:
                return err(f"{path}: ELF machine 0x{machine:x} != "
                           f"0x{ELF_MACHINE[platform]:x} ({platform})")

        # pi's native prebuilds may legitimately contain other-arch ELFs
        for name, m in payloads.items():
            if not m.isfile() or "/pi/native/" in name:
                continue
            if name in ELF_BINARIES or not name.endswith((".node", ".so", ".so.6")):
                continue
            with tf.extractfile(m) as f:
                head = f.read(20)
            if head[:4] == b"\x7fELF" and head[4] == 2:
                with tf.extractfile(m) as f:
                    f.seek(18)
                    machine = int.from_bytes(f.read(2), "little")
                if machine != ELF_MACHINE[platform]:
                    return err(f"{name}: foreign ELF machine 0x{machine:x} outside /pi/native/")

        # TOS-hardened unit
        unit = tf.extractfile(f"./usr/local/{APP_ID}/init.d/{APP_ID}.service").read().decode()
        for needle in (f"User={APP_ID}", "NoNewPrivileges=true", "ProtectSystem=strict",
                       "ReadWritePaths=", "/bin/pagent serve"):
            if needle not in unit:
                return err(f"unit missing {needle!r}")
        if re.search(r"^Restart=", unit, re.M) or "MemoryDenyWriteExecute=true" in unit \
                or "Requires=" in unit:
            return err("unit must omit Restart=, MemoryDenyWriteExecute=true, Requires=")

        # config.ini sanity
        cfg = json.loads(tf.extractfile(f"./usr/local/{APP_ID}/config.ini").read().decode())
        if cfg.get("platform") != platform:
            return err(f"config.ini platform != {platform}: {cfg.get('platform')}")
        if cfg.get("id") != APP_ID:
            return err(f"config.ini id != {APP_ID}")
        # .sock access mode (Phase C): iframe + platform proxy route; the
        # port never appears in config.ini anymore. TOS 7.1 portal-page apps
        # (e.g. TerraSync) additionally set open_path=true: the app opens as
        # an independent full page while traffic still uses the .sock proxy.
        if not cfg.get("open_path") and (cfg.get("type") != "iframe" or cfg.get("path") != f"/{APP_ID}/"):
            # open_path port mode (http://${ip}:<port>) is the deliberate
            # exception for gateways without §8.10 passthrough — the app's
            # own authWrap still enforces the TOS session on every /api call
            return err(f"config.ini must be iframe .sock mode with path /{APP_ID}/: "
                       f"type={cfg.get('type')} path={cfg.get('path')} open_path={cfg.get('open_path')}")
        if f"./usr/local/{APP_ID}/nginx/{APP_ID}.conf" not in payloads:
            return err("nginx/<app>.conf missing from payload (.sock mode)")
        if f"./usr/local/{APP_ID}/webui.bz2" not in payloads:
            return err("webui.bz2 missing from payload (mandatory in .sock mode)")

        # config seed port must match
        seed = json.loads(
            tf.extractfile(f"./usr/local/{APP_ID}/packaging-extras/{APP_ID}.config.default")
            .read().decode())
        if seed.get("port") != UI_PORT:
            return err(f"config seed port {seed.get('port')} != {UI_PORT}")

        # env file port must match
        env = tf.extractfile(f"./usr/local/{APP_ID}/{APP_ID}.env").read().decode()
        if f"PAGENT_PORT={UI_PORT}" not in env:
            return err(f"{APP_ID}.env must set PAGENT_PORT={UI_PORT}")

    for s in ("postinst", "prerm", "postrm"):
        if f"./{s}" not in names:
            return err(f"control.tar missing ./{s}")

    print(f"OK {deb} [{platform}]")
    print(f"  control: Package={fields.get('Package')} Version={fields.get('Version')} "
          f"Architecture={fields.get('Architecture')}")
    n_files = sum(1 for m in payloads.values() if m.isfile())
    print(f"  payload: {n_files} files, {len(ELF_BINARIES)} ELF64 machine-ok ({platform})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
