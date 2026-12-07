#!/usr/bin/env bash
# Build a linux/amd64 binary, migrate the database with it, then swap it in on
# the host, keeping the previous one for rollback. Rolls back by itself if the
# new binary fails its health check. Usage (from the repo root):
#
#   DEPLOY_HOST=my-ssh-alias deploy/deploy.sh
#
# Rolling back only the binary is sound because migrations are expand-only
# (CLAUDE.md): the previous release runs on the migrated schema.
set -euo pipefail

HOST="${DEPLOY_HOST:?set DEPLOY_HOST to the SSH host to deploy to}"
VERSION="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

echo "building ginkgod $VERSION"
CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH:-amd64}" \
  go build -trimpath -ldflags "-s -w -X github.com/blagojsk/ginkgo/internal/cli.version=$VERSION" \
  -o "$OUT/ginkgod" ./cmd/ginkgod

scp -q "$OUT/ginkgod" "$HOST:/opt/ginkgo/ginkgod.new"

ssh "$HOST" 'bash -s' <<'REMOTE'
set -euo pipefail
cd /opt/ginkgo
chmod 0755 ginkgod.new

# Migrate with the new binary, as the service user and with its environment,
# before anything is swapped. On failure the running release is untouched.
if ! sudo -u ginkgo bash -c 'set -a; . /etc/ginkgo/ginkgod.env; exec /opt/ginkgo/ginkgod.new migrate'; then
  echo "migration failed; the running release was left in place" >&2
  rm -f ginkgod.new
  exit 1
fi

[ -f ginkgod ] && cp -p ginkgod ginkgod.prev
mv ginkgod.new ginkgod
systemctl restart ginkgod

for _ in $(seq 1 20); do
  if curl -fsS http://127.0.0.1:8090/healthz >/dev/null 2>&1; then
    echo "healthy: $(curl -fsS http://127.0.0.1:8090/healthz)"
    exit 0
  fi
  sleep 0.5
done

echo "health check failed; recent logs:" >&2
journalctl -u ginkgod -n 30 --no-pager >&2 || true
if [ -f ginkgod.prev ]; then
  echo "rolling back the binary (the schema stays migrated)" >&2
  cp -p ginkgod.prev ginkgod
  systemctl restart ginkgod
fi
exit 1
REMOTE
