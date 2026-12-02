"""TerraMaster Developer Platform Agent API helper.

Reads token from ~/.tdp_curlrc (never from argv). Subcommands:
  apps          list current app entities
  ensure-apps   create missing app entities for given repos (deb, dual-arch)
  submit        create+confirm a version for repo/arch (two-stage task)
  releases      show release assets of an app entity
Usage examples:
  python tdp_submit.py apps
  python tdp_submit.py ensure-apps app1 app2
  python tdp_submit.py submit app1 x86_64
"""
import json
import pathlib
import sys
import time
import urllib.error
import urllib.request

BASE = "https://api-developer.terra-master.com"
GH_OWNER = "ericbyz"
# appId -> GitHub repo name (appIds renamed after repo creation, e.g. when the
# bare appId was already globally occupied on the platform)
REPO_OVERRIDES = {}  # appId 与仓库名后缀不一致时在此映射,如 {"app1-git": "app1"}


def token():
    p = pathlib.Path.home() / ".tdp_curlrc"
    for line in p.read_text(encoding="ascii").splitlines():
        if "Authorization: Bearer" in line:
            return line.split("Bearer ", 1)[1].strip().rstrip('"')
    raise SystemExit("token not found in ~/.tdp_curlrc")


def call(method, path, body=None):
    req = urllib.request.Request(
        BASE + path,
        method=method,
        headers={
            "Authorization": "Bearer " + token(),
            "Accept": "application/json, application/problem+json",
            "Content-Type": "application/json",
        },
        data=json.dumps(body).encode() if body is not None else None,
    )
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            raw = r.read()
            return json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        print(f"HTTP {e.code} on {method} {path}: {e.read().decode(errors='replace')}")
        raise


def repo_url(name):
    return f"https://github.com/{GH_OWNER}/tos-app-{REPO_OVERRIDES.get(name, name)}"


def list_apps():
    return call("GET", "/v1/apps?kind=all")


def ensure_apps(names):
    apps = list_apps()
    have = {(a["app_id"], a["kind"], a["platform"]) for a in apps}
    created = []
    for n in names:
        for plat in ("x86_64", "aarch64"):
            key = (n, "deb", plat)
            if key in have:
                print(f"exists: {n} {plat}")
                continue
            app = call("POST", "/v1/apps", {
                "app_id": n, "kind": "deb", "platform": plat, "repo": repo_url(n),
            })
            print(f"created: {n} {plat} -> {app['id']}")
            created.append((n, plat, app["id"]))
    return created


def asset_url(name, tag, arch):
    repo = REPO_OVERRIDES.get(name, name)
    return (f"https://github.com/{GH_OWNER}/tos-app-{repo}/releases/"
            f"download/{tag}/{name}_{arch}.deb")


def submit(name, arch, tag, app_uuid=None, auto_confirm=True):
    apps = list_apps()
    ent = [a for a in apps if a["app_id"] == name and a["platform"] == arch]
    if not ent:
        raise SystemExit(f"no app entity for {name}/{arch}")
    app_uuid = ent[0]["id"]
    url = asset_url(name, tag, arch)
    print(f"submit {name} {arch} tag={tag}\n  url: {url}")
    task = call("POST", f"/v1/apps/{app_uuid}/versions",
                {"tag": tag, "browser_download_url": url})
    task_id = task["task_id"]
    print(f"  task: {task_id}")
    while True:
        st = call("GET", f"/v1/apps/{app_uuid}/versions/tasks/{task_id}")
        s = st["all_status"]
        if s in (0, 1):
            time.sleep(2)
            continue
        break
    if s == 3:
        print("  FAILED steps:")
        for stage in st["steps"].values():
            for k, step in stage.items():
                if isinstance(step, dict) and step.get("status") == 3:
                    print(f"    [{k}] {step.get('message')}\n      advice: {step.get('advice')}")
        if all(
            not (isinstance(x, dict) and x.get("status") == 3)
            for stage in st["steps"].values() for x in stage.values()
        ):
            print("    (no failed step -> platform-side task fault, may retry)")
        return None
    result = call("GET", f"/v1/apps/{app_uuid}/versions/tasks/{task_id}/result")
    info = {k: result.get(k) for k in
            ("app_name", "app_desc", "version_number", "platform", "file_size", "category")}
    print("  parse result:", json.dumps(info, ensure_ascii=False))
    expect_plat = arch
    if result.get("platform") != expect_plat:
        print(f"  !! platform mismatch: {result.get('platform')} != {expect_plat} -> cancel")
        call("POST", f"/v1/apps/{app_uuid}/versions/tasks/{task_id}/cancel")
        return None
    if not auto_confirm:
        return {"task_id": task_id, "result": info}
    ver = call("POST", f"/v1/apps/{app_uuid}/versions/tasks/{task_id}/confirm")
    print(f"  CONFIRMED version id={ver['id']} status={ver.get('status')} version={ver.get('version')}")
    return ver


def releases(app_uuid):
    return call("GET", f"/v1/apps/{app_uuid}/releases?page=1&per_page=10")


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else "apps"
    if cmd == "apps":
        print(json.dumps(list_apps(), indent=1, ensure_ascii=False))
    elif cmd == "ensure-apps":
        ensure_apps(sys.argv[2:])
    elif cmd == "submit":
        # submit <name> <arch> <tag>
        submit(sys.argv[2], sys.argv[3], sys.argv[4])
    elif cmd == "releases":
        releases(sys.argv[2])
    else:
        print(__doc__)
