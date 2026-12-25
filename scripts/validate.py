#!/usr/bin/env python3
"""Validate pagent TOS package metadata (official rules, guide ch.4/8/14).

Checks config.ini required fields, id charset rules, category limits,
open_path UI mode with port consistency across config.ini / pagent.env /
config seed / unit / lang, lang coverage (26 documented languages, advisory),
icon SVG validity, UPSTREAM pin hygiene, and version lockstep between
config.ini and DEBIAN/control. Exit code 0 = pass.
"""
import json
import os
import re
import sys

REQUIRED = ["id", "icon", "publisher", "exec", "version", "help",
            "category", "platform", "application_type", "user"]
LANG_BASELINE = [
    "zh-cn", "zh-hk", "en-us", "ko-kr", "ja-jp", "de-de", "fr-fr", "it-it",
    "es-es", "hu-hu", "pl-pl", "tr-tr", "ru-ru", "pt-pt", "cs-cz", "da-dk",
    "nl-nl", "nb-no", "sv-se", "el-gr", "ro-ro", "th-th", "vi-vn", "id-id",
    "ar-sa", "he-il",
]
OFFICIAL_CATEGORIES = {
    "Audio_Video_Entertainment", "Photography_Video", "Backup_Sync",
    "Development_Tools", "Utilities", "Web_Services", "Security",
    "Download", "Driver", "Artificial_Intelligence",
}
ID_FORBIDDEN_PREFIX = "tos"
ID_FORBIDDEN_WORDS = {"docker", "bin", "api", "admin"}
RESERVED_PORTS = {22, 80, 443, 445, 3306, 5050, 5432, 6379, 8181, 8443}
# ports registered by sibling TOS apps (internal registry, guide section 二.4)
TAKEN_PORTS = {15280, 18231, 18233, 18234, 18235, 18236, 18238, 18239,
               18240, 18241, 18242, 18243, 18244, 18245, 18246, 18225, 18250}
UI_PORT = 18260

errors: list[str] = []
advisories: list[str] = []


def err(msg: str) -> None:
    errors.append(msg)


def main() -> int:
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    os.chdir(root)

    cfg = json.load(open("config.ini", encoding="utf-8"))

    for field in REQUIRED:
        if field not in cfg:
            err(f"missing required field: {field}")

    app_id = cfg.get("id", "")
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,49}", app_id):
        err(f"id '{app_id}' violates charset rules (lowercase letters/digits/"
            "hyphen, must start with a letter, <=50 chars)")
    if app_id.startswith(ID_FORBIDDEN_PREFIX):
        err(f"id must not start with reserved prefix '{ID_FORBIDDEN_PREFIX}'")
    if app_id in ID_FORBIDDEN_WORDS:
        err(f"id must not be a generic keyword: {app_id}")

    if cfg.get("application_type") != "deb":
        err(f"application_type must be 'deb', got {cfg.get('application_type')!r}")
    if cfg.get("platform") not in ("x86_64", "aarch64"):
        err(f"platform must be x86_64 or aarch64, got {cfg.get('platform')!r}")
    if len(cfg.get("category", [])) > 3:
        err("category must have at most 3 entries")
    for c in cfg.get("category", []):
        if c not in OFFICIAL_CATEGORIES:
            advisories.append(f"category '{c}' is not an official category ID (Appendix A)")
    if not cfg.get("help"):
        err("help URL is mandatory and cannot be empty")
    if "user" not in cfg:
        err("user field is mandatory (official REQUIRED list)")
    # NOTE: the platform reads this field as "which user sees the app" — a
    # dedicated system-user name here hides the app from everyone else's
    # desktop (verified on TOS 7.1: user="pagent" made the app invisible to
    # qaq). Keep it empty for all-users visibility; the service still runs
    # as the dedicated user via the systemd unit.

    # UI mode. Two supported shapes:
    #
    #   .sock mode (guide §8.3.2.2): type=iframe + path=/{app_id}/ — the app
    #     opens as a portal window and traffic flows through the platform
    #     proxy (/v2/proxy/{app}/), whose gateway session-gates and forwards
    #     the §8.10 cookie pair.
    #
    #   open_path mode: open_path=true + path=http://${ip}:<port> — the app
    #     opens as an independent browser tab straight at its own listener.
    #     §8.3.2.1 forbids port mode for apps that rely on the PLATFORM's
    #     session gate; pagent deliberately uses it for installs whose
    #     gateway does not implement the §8.10 cookie passthrough (verified
    #     on TOS 7.1.0610-beta / ly-31), because pagent's own authz layer
    #     re-validates the TOS session on every /api request (authWrap) and
    #     TOS cookies are host-scoped, so the direct port still requires a
    #     valid TOS session.
    if cfg.get("open_path"):
        expected = f"http://${{ip}}:{UI_PORT}"
        if cfg.get("type") is not None:
            err(f"open_path mode must not carry type (got {cfg.get('type')!r})")
        if cfg.get("path") != expected:
            err(f"open_path mode expects path {expected!r}, got {cfg.get('path')!r}")
    else:
        if cfg.get("type") != "iframe":
            err(f"type must be 'iframe' (.sock mode), got {cfg.get('type')!r}")
        if cfg.get("path") != f"/{app_id}/":
            err(f"path must be '/{app_id}/' in .sock mode, got {cfg.get('path')!r}")
    if not os.path.exists("web/dist/index.html"):
        err("web/dist/index.html missing — run `npm run build` in web/ before validating")
    if not os.path.exists(f"nginx/{app_id}.conf"):
        err(f"missing nginx/{app_id}.conf (.sock mode requires it, guide §8.3.2.2)")
    else:
        nconf_raw = open(f"nginx/{app_id}.conf", encoding="utf-8").read()
        nconf = "\n".join(re.sub(r"#.*$", "", l) for l in nconf_raw.splitlines())
        if "server {" in nconf or "server{" in nconf:
            err("nginx conf must not contain server{} blocks (guide §8.11)")
        for needle in (f"location /{app_id}/",
                       f"location ~ ^/v2/proxy/{app_id}/(.*)",
                       "/var/api/pagent.sock",
                       "location = /auth-pagent",
                       "@redirect_to_auth_pagent",
                       "return 302 $scheme://$http_host/tos/",
                       "X-Original-AppId pagent",
                       "proxy_set_header Host $http_host"):
            if needle not in nconf:
                err(f"nginx/{app_id}.conf: missing {needle!r}")
        # the platform's CloudSync conf owns @redirect_to_auth — redefining
        # it would fail nginx -t on every box
        if re.search(r"@redirect_to_auth\b", nconf):
            err("nginx conf must use a unique named redirect (@redirect_to_auth_pagent), "
                "not @redirect_to_auth (owned by CloudSync)")
    if cfg.get("open_path"):
        tcp = open("nginx/pagent-tcp.conf", encoding="utf-8").read()
        for needle in ("location ^~ /pagent/", "location ^~ /v2/proxy/pagent/",
                       f"proxy_pass http://127.0.0.1:{UI_PORT};", "proxy_buffering off;",
                       "proxy_set_header Host $http_host;"):
            if needle not in tcp:
                err(f"nginx/pagent-tcp.conf: missing {needle!r}")
    if not os.path.exists("webui.bz2.stamp") and not os.path.exists("web/dist/index.html"):
        pass  # webui.bz2 itself is produced by build.sh from web/dist
    if f"webui" not in open("scripts/build.sh", encoding="utf-8").read():
        err("build.sh must package webui.bz2 (mandatory in .sock mode)")

    # env file
    env_path = f"{app_id}.env"
    if not os.path.exists(env_path):
        err(f"missing {env_path}")
    elif f"PAGENT_PORT={UI_PORT}" not in open(env_path, encoding="utf-8").read():
        err(f"{env_path} must set PAGENT_PORT={UI_PORT}")

    # config seed
    seed_path = f"packaging-extras/{app_id}.config.default"
    if not os.path.exists(seed_path):
        err(f"missing {seed_path}")
    else:
        try:
            seed = json.load(open(seed_path, encoding="utf-8"))
        except json.JSONDecodeError as e:
            err(f"{seed_path}: invalid JSON: {e}")
        else:
            if seed.get("port") != UI_PORT:
                err(f"{seed_path}: port {seed.get('port')} != {UI_PORT}")
            if seed.get("data_dir") != f"/usr/local/{app_id}/data":
                err(f"{seed_path}: data_dir must be /usr/local/{app_id}/data (self-contained install)")

    # unit: TOS-hardened invariants
    svc_path = f"init.d/{app_id}.service"
    if not os.path.exists(svc_path):
        err(f"missing {svc_path}")
    else:
        svc = open(svc_path, encoding="utf-8").read()
        for needle in (f"User={app_id}", "NoNewPrivileges=true", "ProtectSystem=strict",
                       f"ReadWritePaths=/usr/local/{app_id}/data", "ExecStart=/usr/local/pagent/bin/pagent serve",
                       "ExecStartPre=+/usr/local/pagent/bin/fixperms", "PrivateTmp=false",
                       "ReadWritePaths=/usr/local/pagent/data -/tmp/api"):
            if needle not in svc:
                err(f"{svc_path}: missing {needle!r}")
        fixperms = open("packaging-extras/fixperms.sh", encoding="utf-8").read()
        if re.search(r"chown[^\n]* (?:/var|/tmp)/api\b", svc + fixperms):
            err("pagent must not take ownership of the shared TOS API directory")
        if re.search(r"^Restart=", svc, re.M):
            err(f"{svc_path}: Restart= must be omitted (platform manages lifecycle)")
        if "MemoryDenyWriteExecute=true" in svc:
            err(f"{svc_path}: MemoryDenyWriteExecute=true breaks the Bun runtime (pi)")
        if "Requires=" in svc:
            err(f"{svc_path}: Requires= must not be used")
        # the dev identity must never ship enabled (fail-closed auth)
        if "PAGENT_DEV_USER" in svc:
            err(f"{svc_path}: PAGENT_DEV_USER must not be set in the shipped unit")
        if re.search(r"ReadWritePaths=.*(?<!-)/var/api", svc):
            err(f"{svc_path}: never list /var/api in ReadWritePaths — it is a "
                "symlink to /tmp/api on TOS and fails the mount namespace (226)")

    # lang coverage
    lang_path = f"{app_id}.lang"
    if not os.path.exists(lang_path):
        err(f"missing {lang_path}")
    else:
        content = open(lang_path, encoding="utf-8-sig").read()
        if "\r\n" in content:
            advisories.append("lang file should use LF endings")
        missing = [l for l in LANG_BASELINE if f"[{l}]" not in content]
        if missing:
            advisories.append(f"{len(missing)} documented languages missing: {', '.join(missing)}")
        stale = re.findall(r":1[0-9]{4}", content)
        if stale:
            err(f"{lang_path}: stale port refs {sorted(set(stale))} — the UI is "
                "served at /pagent/ through the platform proxy (no port)")
        for section in re.split(r"\n(?=\[)", content):
            sm = re.match(r"\[([a-z-]+)\]", section)
            if not sm:
                continue
            for key in ("name", "auth", "descript"):
                km = re.search(rf'^{key}\s*=\s*"([^"]*)"', section, re.M)
                if km is None or not km.group(1).strip():
                    err(f"{lang_path}: [{sm.group(1)}] has empty or missing {key}")

    # icon
    icon_rel = cfg.get("icon", "").lstrip("/")
    if not os.path.exists(icon_rel):
        err(f"icon not found: {icon_rel}")
    else:
        svg = open(icon_rel, encoding="utf-8").read()
        if "<svg" not in svg or "</svg>" not in svg:
            err(f"{icon_rel} is not a valid SVG")
        if "viewBox" not in svg:
            err(f"{icon_rel} missing viewBox attribute")
        if os.path.basename(icon_rel) != f"{app_id}.svg":
            err(f"icon filename should be {app_id}.svg")

    # UPSTREAM pin hygiene (pi runtime)
    up = open("UPSTREAM", encoding="utf-8").read()
    if "REPLACE_WITH_UPSTREAM_SHA256" in up:
        err("UPSTREAM: unpinned sha256 placeholder")
    for plat in ("x86_64", "aarch64"):
        if not re.search(rf"^SHA256_{plat}=[0-9a-f]{{64}}", up, re.M):
            err(f"UPSTREAM: missing SHA256_{plat} pin")
        if not re.search(rf"^ASSET_{plat}=\S+", up, re.M):
            err(f"UPSTREAM: missing ASSET_{plat}")

    # version lockstep between config.ini and DEBIAN/control
    ctl_path = "DEBIAN/control"
    if not os.path.exists(ctl_path):
        err("missing DEBIAN/control")
    else:
        ctl = open(ctl_path, encoding="utf-8").read()
        ctl_version = re.search(r"^Version:\s*(\S+)", ctl, re.M)
        if not ctl_version:
            err("DEBIAN/control: missing Version field")
        elif ctl_version.group(1) != cfg.get("version"):
            err(f"DEBIAN/control Version {ctl_version.group(1)} != config.ini {cfg.get('version')}")
        if "Depends:" not in ctl:
            err("DEBIAN/control: missing Depends")

    # CRLF guard for everything shipped in the package
    for path in [env_path, "UPSTREAM", ctl_path, svc_path, seed_path, lang_path,
                 "scripts/fetch_upstream.sh", "scripts/build.sh"]:
        if os.path.exists(path):
            with open(path, "rb") as f:
                if b"\r\n" in f.read():
                    err(f"{path}: CRLF line endings (TOS requires LF)")

    for e in errors:
        print(f"ERROR: {e}")
    for a in advisories:
        print(f"ADVISORY: {a}")
    if errors:
        print(f"\n{len(errors)} error(s), {len(advisories)} advisory(ies)")
        return 1
    print("All validations passed" + (f" ({len(advisories)} advisories)" if advisories else ""))
    return 0


if __name__ == "__main__":
    sys.exit(main())
