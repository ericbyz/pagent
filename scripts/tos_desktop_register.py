#!/usr/bin/env python3
"""Register pagent on the TOS desktop (test-only, mirrors the App Center layout).

Creates /Volume1/@apps/pagent (config.ini + lang + icon + .userid) and one
.oexe desktop entry per locale in /Volume1/@desktop, following the exact JSON
shape of the Terai entries. Fully reversible: delete the .oexe files and the
@apps/pagent directory.
"""
import json
import os
import re
import sys

APP_ID = "pagent"
APPS_DIR = f"/Volume1/@apps/{APP_ID}"
DESKTOP_DIR = "/Volume1/@desktop"
USER_ID = 1000  # qaq, the installing user

# Full field template copied from /Volume1/@desktop/Terai.zh-cn.oexe
TEMPLATE = {
    "group": "", "user": "", "share_folders": None,
    "auth": "", "description": "", "release_note": "", "important": "",
    "exec": True, "open_path": True, "resize": True, "maxmin": False,
    "state": False, "width": 0, "height": 0, "type": "", "help": "",
    "local_version": "", "recommend": False, "beta": True,
    "low_version": "TOS7.0", "category": [], "depend": [], "relation": None,
    "platform": "x86_64", "reset": False, "official": "", "size": 0,
    "time": "", "install": 0, "installPath": "", "thumbs": None, "md5": "",
    "hash": "", "is_running": False, "install_time": "",
    "application_source": "", "reward_url": "", "application_type": "deb",
    "downloads_number": 0, "is_store_app": False, "system_id": APP_ID,
    "package": APP_ID, "all_user_display": False, "compose_project": "",
    "allow_open_in_mobile": False,
}

LOCALES = [
    "zh-cn", "zh-hk", "en-us", "ko-kr", "ja-jp", "de-de", "fr-fr", "it-it",
    "es-es", "hu-hu", "pl-pl", "tr-tr", "ru-ru", "pt-pt", "cs-cz", "da-dk",
    "nl-nl", "nb-no", "sv-se", "el-gr", "ro-ro", "th-th", "vi-vn", "id-id",
    "ar-sa", "he-il",
]


def main() -> int:
    cfg = json.load(open(f"{APPS_DIR}/{APP_ID}.config.ini", encoding="utf-8")) \
        if os.path.exists(f"{APPS_DIR}/{APP_ID}.config.ini") \
        else json.load(open(f"{APPS_DIR}/config.ini", encoding="utf-8"))

    # parse lang: locale -> (name, descript)
    lang = {}
    content = open(f"{APPS_DIR}/{APP_ID}.lang", encoding="utf-8").read()
    for section in re.split(r"\n(?=\[)", content):
        m = re.match(r"\[([a-z-]+)\]", section)
        if not m:
            continue
        loc = m.group(1)
        name = re.search(r'^name\s*=\s*"([^"]*)"', section, re.M)
        desc = re.search(r'^descript\s*=\s*"([^"]*)"', section, re.M)
        if name:
            lang[loc] = (name.group(1), desc.group(1) if desc else "")

    created = 0
    for loc in LOCALES:
        name, desc = lang.get(loc, (cfg.get("id"), ""))
        entry = dict(TEMPLATE)
        entry.update({
            "app_root": APPS_DIR,
            "name": name,
            "auth": cfg.get("publisher", ""),
            "description": desc,
            "id": cfg["id"],
            "icon": cfg.get("icon", ""),
            "publisher": cfg.get("publisher", ""),
            "url": "",
            "path": cfg.get("path", ""),
            "version": cfg.get("version", ""),
            "category": cfg.get("category", []),
            "beta": cfg.get("beta", True),
            "recommend": cfg.get("recommend", False),
            "low_version": cfg.get("low_version", "TOS7.0"),
        })
        out = os.path.join(DESKTOP_DIR, f"{APP_ID}.{loc}.oexe")
        with open(out, "w", encoding="utf-8", newline="\n") as f:
            json.dump(entry, f, ensure_ascii=False)
        os.chmod(out, 0o644)
        created += 1
    print(f"created {created} desktop entries in {DESKTOP_DIR}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
