#!/usr/bin/env bash
# Install a published release on the host: the host downloads the binary for
# its architecture and SHA256SUMS from the GitHub release, verifies both the
# checksum and the version the binary reports, migrates the database with it,
# then swaps it in, keeping the last binary that passed a health check for
# rollback. Rolls back by itself if the new binary fails its health check.
# Usage (from the repo root):
#
#   DEPLOY_HOST=my-ssh-alias VERSION=v0.2.0 deploy/deploy.sh
#
# Rolling back only the binary is sound because migrations are expand-only
# (CLAUDE.md): the previous release runs on the migrated schema.
set -euo pipefail

HOST="${DEPLOY_HOST:?set DEPLOY_HOST to the SSH host to deploy to}"
VERSION="${VERSION:?set VERSION to a published release tag, e.g. v0.2.0 (gh release list)}"
REPO="${GINKGO_REPO:-blagojsk/ginkgo}"
# Both are passed into a remote shell, so only plain tag and owner/name shapes.
if ! [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "VERSION must be a release tag like v0.2.0, not $VERSION" >&2
  exit 1
fi
if ! [[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
  echo "GINKGO_REPO must be owner/name, not $REPO" >&2
  exit 1
fi
echo "deploying $REPO $VERSION to $HOST"

ssh "$HOST" "bash -s -- $VERSION $REPO" <<'REMOTE'
set -euo pipefail
version="$1" repo="$2"
cd /opt/ginkgo

as_ginkgo() { sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; set +a; exec "$@"' ginkgo "$@"; }

case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "no release binary for $(uname -m)" >&2; exit 1 ;;
esac
asset="ginkgod-linux-$arch"
dl="$(mktemp -d)"
trap 'rm -rf "$dl"' EXIT
base="https://github.com/$repo/releases/download/$version"
for f in "$asset" SHA256SUMS; do
  curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$dl/$f" "$base/$f"
done
# Exactly this asset's line; an empty match fails too ("no properly formatted checksum lines").
if ! (cd "$dl" && grep -E "^[0-9a-f]{64}  $asset\$" SHA256SUMS | sha256sum --check --strict --quiet -); then
  echo "$asset does not match the release's SHA256SUMS; nothing was changed" >&2
  exit 1
fi
install -m 0755 "$dl/$asset" ginkgod.new
# The release must be the version asked for, built from a clean tree.
got="$(as_ginkgo /opt/ginkgo/ginkgod.new version)"
case "$got" in
  *"\"version\":\"$version\""*"\"modified\":false"*) echo "verified $asset $version" ;;
  *) echo "the downloaded binary reports $got, not a clean $version; nothing was changed" >&2
     rm -f ginkgod.new; exit 1 ;;
esac

# Where the service listens, as its environment says; a bare ":port" is all interfaces.
addr="$(as_ginkgo bash -c 'echo "${GINKGO_ADDR:-127.0.0.1:8090}"')"
case "$addr" in :*) addr="127.0.0.1$addr" ;; esac

# Healthy means the given binary is the one answering: /version matches it. A
# release from before /version has no version command; for it, answering
# /healthz at all is the best check there is.
healthy() {
  local want url="http://$addr/version" got
  if ! want="$(as_ginkgo "$1" version 2>/dev/null)"; then
    want="" url="http://$addr/healthz"
  fi
  for _ in $(seq 1 20); do
    if got="$(curl -fsS "$url" 2>/dev/null)" && { [ -z "$want" ] || [ "$got" = "$want" ]; }; then
      echo "healthy: ${want:-$got}"
      return 0
    fi
    sleep 0.5
  done
  return 1
}

# Keep the running binary for rollback only if it is the one serving, healthily.
if [ -f ginkgod ] && healthy /opt/ginkgo/ginkgod; then
  cp -p ginkgod ginkgod.prev.tmp && mv -f ginkgod.prev.tmp ginkgod.prev
fi

# Migrate with the new binary, as the service user and with its environment,
# before anything is swapped. On failure the running release is untouched.
if ! as_ginkgo /opt/ginkgo/ginkgod.new migrate; then
  echo "migration failed; the running release was left in place" >&2
  rm -f ginkgod.new
  exit 1
fi

mv -f ginkgod.new ginkgod
systemctl restart ginkgod
if healthy /opt/ginkgo/ginkgod; then
  exit 0
fi

echo "health check failed; recent logs:" >&2
journalctl -u ginkgod -n 30 --no-pager >&2 || true
if [ ! -f ginkgod.prev ]; then
  echo "no previous healthy binary to roll back to" >&2
  exit 1
fi
echo "rolling back the binary (the schema stays migrated)" >&2
# A new file renamed over the old: cp onto a running binary fails with ETXTBSY.
cp -p ginkgod.prev ginkgod.rollback && mv -f ginkgod.rollback ginkgod
systemctl restart ginkgod
if healthy /opt/ginkgo/ginkgod; then
  echo "rolled back" >&2
else
  echo "the rolled-back binary is not healthy either" >&2
fi
exit 1
REMOTE
