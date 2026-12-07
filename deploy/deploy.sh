#!/usr/bin/env bash
# Build a linux/amd64 binary, migrate the database with it, then swap it in on
# the host, keeping the last binary that passed a health check for rollback.
# Rolls back by itself if the new binary fails its health check. Usage (from
# the repo root):
#
#   DEPLOY_HOST=my-ssh-alias deploy/deploy.sh
#
# Rolling back only the binary is sound because migrations are expand-only
# (CLAUDE.md): the previous release runs on the migrated schema.
set -euo pipefail

HOST="${DEPLOY_HOST:?set DEPLOY_HOST to the SSH host to deploy to}"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

# The toolchain stamps the version from git: the tag, the revision, and
# whether the tree was dirty. A dirty build could not be traced to a commit.
CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH:-amd64}" \
  go build -trimpath -ldflags "-s -w" -o "$OUT/ginkgod" ./cmd/ginkgod
if ! go version -m "$OUT/ginkgod" | grep -qxF $'\tbuild\tvcs.modified=false'; then
  echo "refusing to deploy a build of a dirty or untracked tree; commit first" >&2
  exit 1
fi
echo "built ginkgod $(go version -m "$OUT/ginkgod" | awk '$1 == "mod" { print $3 }')"

scp -q "$OUT/ginkgod" "$HOST:/opt/ginkgo/ginkgod.new"

ssh "$HOST" 'bash -s' <<'REMOTE'
set -euo pipefail
cd /opt/ginkgo
chmod 0755 ginkgod.new

as_ginkgo() { sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; set +a; exec "$@"' ginkgo "$@"; }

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
