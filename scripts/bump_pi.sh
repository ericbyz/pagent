#!/usr/bin/env bash
# Bump the pinned pi version: UPSTREAM in lockstep.
# Usage: ./scripts/bump_pi.sh 1.8.0
# After bumping, fill the new SHA256 values from the upstream release
# SHA256SUMS, review pi's release notes, then run ./build.sh
set -euo pipefail

NEW_VERSION="${1:?usage: bump_pi.sh <version>}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${REPO_ROOT}"

sed -i "s/^UPSTREAM_TAG=.*/UPSTREAM_TAG=v${NEW_VERSION}/" UPSTREAM
sed -i "s/^UPSTREAM_VERSION=.*/UPSTREAM_VERSION=${NEW_VERSION}/" UPSTREAM
# pi asset names do not embed the version; only re-pin hashes
sed -i "s/^SHA256_x86_64=.*/SHA256_x86_64=REPLACE_WITH_UPSTREAM_SHA256/" UPSTREAM
sed -i "s/^SHA256_aarch64=.*/SHA256_aarch64=REPLACE_WITH_UPSTREAM_SHA256/" UPSTREAM

echo "pi pin bumped to ${NEW_VERSION}"
echo "NEXT STEPS:"
echo "  1. fetch the upstream SHA256SUMS for v${NEW_VERSION} and fill in"
echo "     SHA256_x86_64 / SHA256_aarch64 in UPSTREAM"
echo "  2. review pi release notes for breaking changes (bridge, RPC, skills)"
echo "  3. bump the bridge devDependency in bridge/package.json to match"
echo "  4. run ./build.sh && ./scripts/validate.py"
