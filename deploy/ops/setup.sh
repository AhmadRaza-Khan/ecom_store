#!/usr/bin/env bash
# One-time server setup for the ops console (spec 31). Run as root on the
# droplet after the platform is installed in /opt/sooquna. Idempotent.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"

# Users: ops-api, the decoy, and the SSH jump user (no shell).
id sooquna-ops    >/dev/null 2>&1 || useradd --system --home /var/lib/sooquna-ops --shell /usr/sbin/nologin sooquna-ops
id sooquna-decoy  >/dev/null 2>&1 || useradd --system --home /var/lib/sooquna-decoy --shell /usr/sbin/nologin sooquna-decoy
id opsjump        >/dev/null 2>&1 || useradd --create-home --shell /usr/sbin/nologin opsjump
install -d -m 700 -o opsjump -g opsjump /home/opsjump/.ssh
touch /home/opsjump/.ssh/authorized_keys
chown opsjump:opsjump /home/opsjump/.ssh/authorized_keys
chmod 600 /home/opsjump/.ssh/authorized_keys

# sshd: key-only, opsjump forwards one port and nothing else.
install -m 644 "$here/sshd/opsjump.conf" /etc/ssh/sshd_config.d/50-opsjump.conf
sshd -t
systemctl reload ssh || systemctl reload sshd

# CA, server certificate, data directories (owner-only).
install -d -m 700 -o sooquna-ops -g sooquna-ops /var/lib/sooquna-ops /var/lib/sooquna-ops/tls /var/log/sooquna-ops
if [ ! -f /var/lib/sooquna-ops/tls/ca.key ]; then
  sudo -u sooquna-ops env OPS_TLS_DIR=/var/lib/sooquna-ops/tls /opt/sooquna/bin/opsctl ca init
fi

# Services.
install -m 644 "$here/systemd/sooquna-ops-api.service" "$here/systemd/sooquna-ops-decoy.service" /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now sooquna-ops-decoy
[ -f /etc/sooquna/ops-api.env ] && systemctl enable --now sooquna-ops-api || echo "write /etc/sooquna/ops-api.env, then: systemctl enable --now sooquna-ops-api"

# Firewall and bans.
install -m 644 "$here/nftables/ops.nft" /etc/nftables.d/sooquna.nft 2>/dev/null || install -D -m 644 "$here/nftables/ops.nft" /etc/nftables.d/sooquna.nft
nft -f /etc/nftables.d/sooquna.nft
install -m 644 "$here/fail2ban/filter.d/sooquna-decoy.conf" /etc/fail2ban/filter.d/
install -m 644 "$here/fail2ban/jail.d/sooquna.conf" /etc/fail2ban/jail.d/
install -d -m 750 -o sooquna-decoy -g sooquna-decoy /var/lib/sooquna-decoy
touch /var/lib/sooquna-decoy/banned.txt && chown sooquna-decoy:sooquna-decoy /var/lib/sooquna-decoy/banned.txt
systemctl restart fail2ban

# Caddy decoy routes.
install -m 644 "$here/caddy/ops-decoy.caddy" /etc/caddy/ops-decoy.caddy
echo "Add 'import /etc/caddy/ops-decoy.caddy' to each public site block, then: systemctl reload caddy"
echo "Done. Verify with: ss -tlnp | grep -E '7443|7480'   (both must show 127.0.0.1 only)"
