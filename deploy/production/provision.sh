#!/usr/bin/env bash
# Prepares a fresh Ubuntu 24.04 droplet for Sooquna. Run once as root, from a
# checkout of the repo (or a copy of deploy/):
#
#   scp -r deploy root@DROPLET:/root/sooquna-deploy
#   ssh root@DROPLET 'bash /root/sooquna-deploy/production/provision.sh'
#
# Safe to re-run: it only adds what's missing and never overwrites
# /etc/sooquna/sooquna.env or /etc/caddy/caddy.env.
#
# Options (environment):
#   SSH_ALLOW=any            SSH from anywhere (keys only, fail2ban) — the default
#   SSH_ALLOW="1.2.3.4 …"    SSH only from these addresses
#   SWAP_GB=2
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
deploy_root=$(dirname "$here")
[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
. /etc/os-release
[[ "$ID" == "ubuntu" ]] || echo "warning: written for Ubuntu (24.04/26.04), this is ${PRETTY_NAME}" >&2

step() { printf '\n== %s\n' "$*"; }

step "packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get upgrade -yq
apt-get install -yq --no-install-recommends ca-certificates curl jq rsync openssl nftables fail2ban \
  unattended-upgrades docker.io docker-compose-v2 postgresql-client libcap2-bin age
systemctl enable --now docker
dpkg-reconfigure -f noninteractive unattended-upgrades

step "swap"
if ! swapon --show | grep -q .; then
  fallocate -l "${SWAP_GB:-2}G" /swapfile && chmod 600 /swapfile && mkswap /swapfile >/dev/null && swapon /swapfile
  grep -q '^/swapfile' /etc/fstab || echo '/swapfile none swap sw 0 0' >> /etc/fstab
fi
cat > /etc/sysctl.d/90-sooquna.conf <<'EOF'
vm.swappiness = 10
net.core.somaxconn = 4096
net.ipv4.tcp_fin_timeout = 15
fs.file-max = 1048576
EOF
sysctl -q --system

step "deploy user"
if ! id deploy >/dev/null 2>&1; then
  useradd --create-home --shell /bin/bash deploy
fi
usermod -aG docker deploy
install -d -m 700 -o deploy -g deploy /home/deploy/.ssh
if [[ -f /root/.ssh/authorized_keys && ! -s /home/deploy/.ssh/authorized_keys ]]; then
  install -m 600 -o deploy -g deploy /root/.ssh/authorized_keys /home/deploy/.ssh/authorized_keys
fi
# deploy.sh reloads Caddy after a website release; nothing else needs root.
cat > /etc/sudoers.d/sooquna-deploy <<'EOF'
deploy ALL=(root) NOPASSWD: /usr/bin/systemctl reload caddy, /usr/bin/systemctl restart caddy
EOF
chmod 440 /etc/sudoers.d/sooquna-deploy

step "ssh: keys only"
cat > /etc/ssh/sshd_config.d/10-sooquna.conf <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
EOF
# Root keeps key-only access: config in /etc and re-running this script need it.
sshd -t   # refuse to continue with a broken sshd config
# Ubuntu 24.04+ may start sshd on demand (ssh.socket): new connections read the
# new config then; reload only a running service.
if systemctl is-active --quiet ssh; then systemctl reload ssh; fi

step "firewall (nftables): 80, 443 and SSH"
install -d /etc/nftables.d
nftfile=/etc/nftables.d/sooquna.nft
cp "$deploy_root/ops/nftables/ops.nft" "$nftfile"
if [[ "${SSH_ALLOW:-any}" == "any" ]]; then
  sed -i 's/ip saddr @operators tcp dport 22 accept/tcp dport 22 accept/' "$nftfile"
else
  ips=$(echo "$SSH_ALLOW" | tr ' ' ',')
  sed -i "s/elements = { 192.0.2.10 }.*/elements = { $ips }/" "$nftfile"
fi
# The decoy's egress rules name its user, which exists once the ops console
# is installed (deploy/ops/setup.sh re-applies the full file then).
if ! id sooquna-decoy >/dev/null 2>&1; then
  sed -i '/skuid "sooquna-decoy"/d' "$nftfile"
fi
grep -q 'include "/etc/nftables.d/\*.nft"' /etc/nftables.conf || echo 'include "/etc/nftables.d/*.nft"' >> /etc/nftables.conf
nft delete table inet sooquna 2>/dev/null || true
nft -f "$nftfile"
systemctl enable nftables
cat > /etc/fail2ban/jail.d/sshd.local <<'EOF'
[sshd]
enabled = true
backend = systemd
maxretry = 5
bantime = 1h
EOF
systemctl restart fail2ban

step "caddy (with the Cloudflare DNS and IP-range plugins)"
id caddy >/dev/null 2>&1 || useradd --system --home /var/lib/caddy --create-home --shell /usr/sbin/nologin caddy
if [[ ! -x /usr/local/bin/caddy ]] || [[ "${UPGRADE_CADDY:-0}" == "1" ]]; then
  arch=$(dpkg --print-architecture)
  curl -fsSL -o /tmp/caddy "https://caddyserver.com/api/download?os=linux&arch=${arch}&p=github.com%2Fcaddy-dns%2Fcloudflare&p=github.com%2FWeidiDeng%2Fcaddy-cloudflare-ip"
  install -m 755 /tmp/caddy /usr/local/bin/caddy
  setcap cap_net_bind_service=+ep /usr/local/bin/caddy
fi
install -d -m 755 /etc/caddy /etc/caddy/sites
install -d -m 750 -o caddy -g caddy /var/log/caddy
touch /etc/caddy/sites/00-none.caddy
install -m 644 "$here/Caddyfile" /etc/caddy/Caddyfile
if [[ ! -f /etc/caddy/caddy.env ]]; then
  install -m 600 "$here/caddy.env.example" /etc/caddy/caddy.env
  echo "  -> fill /etc/caddy/caddy.env" >&2
fi
cat > /etc/systemd/system/caddy.service <<'EOF'
[Unit]
Description=Caddy
After=network-online.target docker.service
Wants=network-online.target

[Service]
Type=notify
User=caddy
Group=caddy
EnvironmentFile=/etc/caddy/caddy.env
ExecStart=/usr/local/bin/caddy run --config /etc/caddy/Caddyfile
ExecReload=/usr/local/bin/caddy reload --config /etc/caddy/Caddyfile --force
TimeoutStopSec=5s
LimitNOFILE=1048576
PrivateTmp=true
ProtectSystem=full
AmbientCapabilities=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable caddy

step "folders"
install -d -m 755 -o deploy -g deploy /opt/sooquna
for site in admin marketing marketing-qa; do
  # deploy.sh switches /srv/sooquna/<site>/current, so deploy owns the site folder too.
  install -d -m 755 -o deploy -g deploy "/srv/sooquna/$site" "/srv/sooquna/$site/releases"
done
# The sooquna CLI's downloads (sooquna.com/cli/, specs-v2/47).
install -d -m 755 -o deploy -g deploy /srv/sooquna/cli
install -m 644 -o deploy -g deploy "$here/docker-compose.yml" /opt/sooquna/docker-compose.yml
install -m 755 -o deploy -g deploy "$here/deploy.sh" "$here/db-bootstrap.sh" "$here/backup.sh" "$here/restore-drill.sh" /opt/sooquna/
install -d -m 750 -o root -g deploy /etc/sooquna

step "nightly database backup (enabled once BACKUP_* are set: docs/runbooks/restore.md)"
cat > /etc/systemd/system/sooquna-backup.service <<'EOF2'
[Unit]
Description=Sooquna database backup
After=network-online.target docker.service

[Service]
Type=oneshot
User=deploy
ExecStart=/opt/sooquna/backup.sh
EOF2
cat > /etc/systemd/system/sooquna-backup.timer <<'EOF2'
[Unit]
Description=Nightly Sooquna database backup

[Timer]
OnCalendar=*-*-* 01:30:00 UTC
RandomizedDelaySec=15m
Persistent=true

[Install]
WantedBy=timers.target
EOF2
systemctl daemon-reload

step "secrets"
env=/etc/sooquna/sooquna.env
if [[ ! -f "$env" ]]; then
  install -m 640 -o root -g deploy "$here/sooquna.env.example" "$env"
  set_secret() { sed -i "s|^$1=.*|$1=$2|" "$env"; }
  set_secret ENCRYPTION_KEYS "k$(date -u +%Y%m%d):$(openssl rand -base64 32)"
  set_secret OAUTH_HMAC_SECRETS "$(openssl rand -base64 32)"
  set_secret MEDIA_SIGNING_KEY "$(openssl rand -base64 32)"
  set_secret MEILI_MASTER_KEY "$(openssl rand -hex 24)"
  set_secret SMTP2GO_WEBHOOK_TOKEN "$(openssl rand -hex 16)"
  ip4=$(curl -fsS http://169.254.169.254/metadata/v1/reserved_ip/ipv4/ip_address 2>/dev/null || true)
  [[ -n "$ip4" ]] || ip4=$(curl -fsS http://169.254.169.254/metadata/v1/interfaces/public/0/ipv4/address)
  set_secret INGRESS_IPV4 "$ip4"
  echo "  -> generated secrets in $env; fill the rest (database, R2, SMTP2GO, Turnstile)" >&2
  echo "  -> back up ENCRYPTION_KEYS somewhere safe: without it, encrypted data can't be read" >&2
fi

step "done"
cat <<EOF
Next (docs/runbooks/deploy-digitalocean.md):
  1. fill /etc/caddy/caddy.env and /etc/sooquna/sooquna.env
  2. sudo -u deploy /opt/sooquna/db-bootstrap.sh '<doadmin connection URL>'  (paste the output into sooquna.env)
  3. as deploy: docker login ghcr.io, then /opt/sooquna/deploy.sh <version>
  4. systemctl start caddy
EOF
