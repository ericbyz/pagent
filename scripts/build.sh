#!/usr/bin/env bash
# ============================================================
# Build TOS deb packages for pagent (x86_64 + aarch64)
# ============================================================
# Usage:
#   ./build.sh              # build both platforms
#   ./build.sh x86_64       # build one platform
#
# Unlike the verbatim-upstream TOS apps, pagent is an original app:
#   - the Go host is cross-compiled here (CGO_ENABLED=0, static)
#   - the pi runtime is downloaded and pinned via UPSTREAM
#   - the bridge extension is compiled TS (bridge/dist, no runtime deps)
# Flow: read pins -> check version lockstep -> build web+bridge -> fetch pi
# -> stage -> pack .deb (dpkg-deb or scripts/pack_deb.py) -> .sha256
# ============================================================
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${REPO_ROOT}"

BUILD_DIR="build"
OUTPUT_DIR="${BUILD_DIR}/output"
mkdir -p "${OUTPUT_DIR}"

APP_ID="pagent"

# python3 on Linux CI; on Windows the Store python3 stub may exist but not
# work, so probe for a python that can actually run
PYTHON_BIN=""
for candidate in python3 python; do
    if command -v "${candidate}" >/dev/null 2>&1 && "${candidate}" -c 'import json' 2>/dev/null; then
        PYTHON_BIN="${candidate}"
        break
    fi
done
[[ -n "${PYTHON_BIN}" ]] || { echo "ERROR: no working python found" >&2; exit 1; }

# ---- pi pin (UPSTREAM) ----
declare -A PIN
while IFS='=' read -r key value; do
    [[ -z "${key}" || "${key}" =~ ^# ]] && continue
    PIN["${key}"]="${value}"
done < UPSTREAM
PI_TAG="${PIN[UPSTREAM_TAG]}"
PI_VERSION="${PIN[UPSTREAM_VERSION]}"

# ---- pagent version: config.ini is the source of truth ----
APP_VERSION=$(${PYTHON_BIN} -c "import json; print(json.load(open('config.ini'))['version'])")
CONTROL_VERSION=$(sed -n 's/^Version: //p' DEBIAN/control)
if [[ "${CONTROL_VERSION}" != "${APP_VERSION}" ]]; then
    echo "ERROR: DEBIAN/control Version (${CONTROL_VERSION}) != config.ini version (${APP_VERSION})" >&2
    exit 1
fi

# ---- build web UI + bridge extension (skipped when already built) ----
if [[ ! -f web/dist/index.html ]]; then
    echo "=== building web UI"
    (cd web && npm ci --no-audit --no-fund && npm run build)
fi
if [[ ! -f bridge/dist/index.js ]]; then
    echo "=== building bridge extension"
    (cd bridge && npm ci --no-audit --no-fund && npm run build)
fi

# ---- fetch + verify pi assets ----
EVALS="$(bash scripts/fetch_upstream.sh)"
X64_FILE="$(sed -n 's/^FETCHED_X64=//p' <<< "${EVALS}")"
A64_FILE="$(sed -n 's/^FETCHED_A64=//p' <<< "${EVALS}")"
declare -A PI_ASSET=( [x86_64]="${X64_FILE}" [aarch64]="${A64_FILE}" )

platform_to_dpkg() {
    case "$1" in
        x86_64)  echo "amd64" ;;
        aarch64) echo "arm64" ;;
        *) echo "ERROR: unknown platform $1" >&2; exit 1 ;;
    esac
}
platform_to_goarch() {
    case "$1" in
        x86_64)  echo "amd64" ;;
        aarch64) echo "arm64" ;;
        *) echo "ERROR: unknown platform $1" >&2; exit 1 ;;
    esac
}

build_platform() {
    local platform="$1"
    local dpkg_arch goarch
    dpkg_arch="$(platform_to_dpkg "${platform}")"
    goarch="$(platform_to_goarch "${platform}")"
    local staging="${BUILD_DIR}/${platform}/staging"

    echo "=== Building ${APP_ID} v${APP_VERSION} (pi ${PI_VERSION}) for ${platform} (${dpkg_arch}) ==="
    rm -rf "${BUILD_DIR}/${platform}"
    mkdir -p "${staging}/usr/local/${APP_ID}/bin" \
             "${staging}/usr/local/${APP_ID}/bridge" \
             "${staging}/usr/local/${APP_ID}/images/icons" \
             "${staging}/usr/local/${APP_ID}/init.d" \
             "${staging}/usr/local/${APP_ID}/nginx" \
             "${staging}/usr/local/${APP_ID}/packaging-extras" \
             "${staging}/usr/local/${APP_ID}/resources/skills" \
             "${staging}/usr/local/${APP_ID}/data/workspace" \
             "${staging}/usr/local/${APP_ID}/data/pi-home" \
             "${staging}/usr/local/${APP_ID}/data/skills" \
             "${staging}/usr/local/${APP_ID}/data/sessions" \
             "${staging}/usr/share/doc/${APP_ID}" \
             "${staging}/DEBIAN"

    # ---- Go host (static, cross-compiled) ----
    echo "  go build GOOS=linux GOARCH=${goarch}"
    GOOS=linux GOARCH="${goarch}" CGO_ENABLED=0 \
    go build -trimpath \
        -ldflags "-s -w -X github.com/ericbyz/pagent/internal/version.Version=${APP_VERSION} -X github.com/ericbyz/pagent/internal/version.Pi=${PI_VERSION}" \
        -o "${staging}/usr/local/${APP_ID}/bin/pagent" ./cmd/pagent
    chmod 755 "${staging}/usr/local/${APP_ID}/bin/pagent"

    # ---- pi runtime (extract the release tarball verbatim: pi/pi + docs +
    #      theme + wasm assets all travel together) ----
    local pi_dest="${staging}/usr/local/${APP_ID}/pi"
    mkdir -p "${pi_dest}"
    tar -xzf "${PI_ASSET[${platform}]}" -C "${pi_dest}" --strip-components=1
    chmod 755 "${pi_dest}/pi"

    # ---- bridge extension (compiled, dependency-free JS) ----
    for js in bridge/dist/*.js; do
        install -m 644 "$js" "${staging}/usr/local/${APP_ID}/bridge/$(basename "$js")"
    done

    # ---- metadata + docs ----
    install -m 644 config.ini    "${staging}/usr/local/${APP_ID}/config.ini"
    install -m 644 pagent.env    "${staging}/usr/local/${APP_ID}/pagent.env"
    install -m 644 pagent.lang   "${staging}/usr/local/${APP_ID}/pagent.lang"
    install -m 755 packaging-extras/fixperms.sh "${staging}/usr/local/${APP_ID}/bin/fixperms"
    install -m 644 images/icons/pagent.svg "${staging}/usr/local/${APP_ID}/images/icons/pagent.svg"
    install -m 644 init.d/pagent.service "${staging}/usr/local/${APP_ID}/init.d/pagent.service"
    install -m 644 packaging-extras/pagent.config.default "${staging}/usr/local/${APP_ID}/packaging-extras/pagent.config.default"
    # .sock access mode (guide §8.3.2.2): nginx include + webui.bz2 archive.
    # The platform copies nginx/<app>.conf to conf.d on App Center installs;
    # webui.bz2 is the fallback page source the platform can serve itself.
    local route=nginx/pagent.conf
    if grep -q '^PAGENT_SOCK=off$' pagent.env; then
        route=nginx/pagent-tcp.conf
    fi
    install -m 644 "$route" "${staging}/usr/local/${APP_ID}/nginx/pagent.conf"
    echo "  webui.bz2 (tar -cj of web/dist)"
    tar -cjf "${staging}/usr/local/${APP_ID}/webui.bz2" -C web/dist .

    # ---- builtin skills (read-only layer for the agent) ----
    cp -r skills/builtin/. "${staging}/usr/local/${APP_ID}/resources/skills/"

    cat > "${staging}/usr/share/doc/${APP_ID}/copyright" <<EOF
Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/
Upstream-Name: pagent
Upstream-Homepage: https://github.com/ericbyz/pagent
Source: https://github.com/ericbyz/pagent

Files: *
Copyright: $(date +%Y) ericbyz
License: MIT
 The full MIT license text is in the packaging repository (LICENSE).

Files: usr/local/pagent/pi/*
Copyright: $(date +%Y) Mario Zechner and pi contributors
License: MIT
 The pi agent runtime is pinned from ${PIN[UPSTREAM_REPO]} ${PI_TAG}
 (MIT). sha256 values are recorded in the UPSTREAM file of this
 repository. See also /usr/share/doc/${APP_ID}/copyright upstream
 notice in NOTICE.
EOF
    {
        echo "pagent (${APP_VERSION}) upstream; urgency=low"
        echo
        echo "  * pagent ${APP_VERSION} with pi ${PI_VERSION} for TOS."
        echo "    pi asset sha256 pinned in the UPSTREAM file of the packaging repository."
        echo
        echo " -- ericbyz <ericbyz@users.noreply.github.com>  $(date -R)"
    } | gzip -9 > "${staging}/usr/share/doc/${APP_ID}/changelog.gz"

    # ---- per-platform metadata ----
    install -m 644 DEBIAN/control "${staging}/DEBIAN/control"
    ${PYTHON_BIN} - "$staging" "${dpkg_arch}" "${platform}" <<'PYEOF'
import json, re, sys
staging, dpkg_arch, platform = sys.argv[1], sys.argv[2], sys.argv[3]
app_root = f"{staging}/usr/local/pagent"
cfg = json.load(open(f"{app_root}/config.ini", encoding="utf-8"))
cfg["platform"] = platform
with open(f"{app_root}/config.ini", "w", encoding="utf-8", newline="\n") as f:
    json.dump(cfg, f, ensure_ascii=False, indent=2)
    f.write("\n")
ctl = open(f"{staging}/DEBIAN/control", encoding="utf-8").read()
ctl = re.sub(r"^Architecture:.*$", f"Architecture: {dpkg_arch}", ctl, flags=re.M)
with open(f"{staging}/DEBIAN/control", "w", encoding="utf-8", newline="\n") as f:
    f.write(ctl)
print(f"  config.ini platform={platform}, control Architecture={dpkg_arch}")
PYEOF

    # ---- maintainer scripts ----
    for s in postinst prerm postrm; do
        install -m 755 "DEBIAN/${s}" "${staging}/DEBIAN/${s}"
    done

    # ---- pack ----
    local out="${OUTPUT_DIR}/${APP_ID}_${platform}.deb"
    if command -v dpkg-deb >/dev/null 2>&1; then
        # -Zxz: newer dpkg (Ubuntu 24.04) defaults to zstd, which TOS 7's
        # dpkg (Ubuntu 22.04, 1.21.x) cannot unpack. xz is safe everywhere.
        dpkg-deb --root-owner-group -Zxz --build "${staging}" "${out}"
    else
        ${PYTHON_BIN} scripts/pack_deb.py --staging "${staging}" --output "${out}"
    fi
    (cd "${OUTPUT_DIR}" && sha256sum "$(basename "${out}")" > "$(basename "${out}").sha256")
    ${PYTHON_BIN} scripts/unpack_check.py "${out}" "${platform}" "${APP_VERSION}"
    echo "=== done: ${out}"
}

PLATFORMS=("$@")
[[ ${#PLATFORMS[@]} -eq 0 ]] && PLATFORMS=(x86_64 aarch64)
for p in "${PLATFORMS[@]}"; do
    build_platform "${p}"
done

echo
echo "=== Artifacts ==="
ls -lh "${OUTPUT_DIR}"
