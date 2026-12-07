#!/usr/bin/env bash
# One-time host setup. Run on the server as root, from a directory holding
# the deploy/ files:
#
#   ./provision.sh memory.example.com
#
# Idempotent: re-running only fills in what is missing. Expects PostgreSQL
# (with pg_trgm) and nginx already installed; certbot is optional.
set -euo pipefail

DOMAIN="${1:?usage: provision.sh <domain>}"
HERE="$(cd "$(dirname "$0")" && pwd)"

[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }

# 1. Service user.
id ginkgo >/dev/null 2>&1 || useradd --system --home-dir /nonexistent --shell /usr/sbin/nologin ginkgo
install -d -o root -g root -m 0755 /opt/ginkgo

# 2. Database: role with peer auth over the local socket, owned database,
#    extensions created here because the app role isn't a superuser.
sudo -u postgres psql -v ON_ERROR_STOP=1 -q <<'SQL'
SELECT 'CREATE ROLE ginkgo LOGIN' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ginkgo') \gexec
SELECT 'CREATE DATABASE ginkgo OWNER ginkgo' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'ginkgo') \gexec
SQL
sudo -u postgres psql -v ON_ERROR_STOP=1 -q -d ginkgo -c 'CREATE EXTENSION IF NOT EXISTS pg_trgm'
sudo -u postgres psql -v ON_ERROR_STOP=1 -q -d ginkgo -c 'CREATE EXTENSION IF NOT EXISTS vector' \
  || echo "note: pgvector not installed; only needed for future semantic search"

# Peer auth check: the ginkgo OS user must reach the ginkgo role over the socket.
sudo -u ginkgo psql -q -d ginkgo -c 'SELECT 1' >/dev/null \
  || { echo "ginkgo cannot connect over the local socket; check pg_hba.conf for 'local all all peer'" >&2; exit 1; }

# 3. Environment file.
install -d -o root -g ginkgo -m 0750 /etc/ginkgo
[ -f /etc/ginkgo/ginkgod.env ] || install -o root -g ginkgo -m 0640 "$HERE/ginkgod.env.example" /etc/ginkgo/ginkgod.env

# 4. systemd unit (started by the first deploy, once a binary exists).
install -o root -g root -m 0644 "$HERE/ginkgod.service" /etc/systemd/system/ginkgod.service
systemctl daemon-reload
systemctl enable ginkgod >/dev/null

# 5. nginx site.
if [ ! -f /etc/nginx/sites-available/ginkgo ]; then
  sed "s/__DOMAIN__/${DOMAIN}/g" "$HERE/ginkgod.nginx" > /etc/nginx/sites-available/ginkgo
  ln -sf /etc/nginx/sites-available/ginkgo /etc/nginx/sites-enabled/ginkgo
  nginx -t
  systemctl reload nginx
fi

# 6. TLS (needs DNS for $DOMAIN pointing at this host).
if command -v certbot >/dev/null && [ ! -d "/etc/letsencrypt/live/${DOMAIN}" ]; then
  certbot --nginx --non-interactive --redirect -d "$DOMAIN" \
    || echo "certbot failed: point DNS for $DOMAIN here, then run: certbot --nginx --redirect -d $DOMAIN"
fi

echo "provisioned. next: make deploy DEPLOY_HOST=<host> VERSION=<release tag> (from your machine)"
