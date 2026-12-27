#!/usr/bin/env bash
# ==============================================================================
# Kredit Cloudcone VPS Bootstrap Script (Ubuntu 24.04 LTS)
# Run as root: sudo bash setup-vps.sh
# ==============================================================================
set -euo pipefail

if [[ $EUID -ne 0 ]]; then
   echo "This script must be run as root (use: sudo bash setup-vps.sh)" 1>&2
   exit 1
fi

echo "===> [1/6] Updating system packages..."
apt-get update -y
DEBIAN_FRONTEND=noninteractive apt-get upgrade -y
apt-get install -y curl git ufw ca-certificates openssl jq gnupg

echo "===> [2/6] Installing Docker CE and Docker Compose plugin..."
install -m 0755 -d /etc/apt/keyrings
if [[ ! -f /etc/apt/keyrings/docker.asc ]]; then
    curl --proto '=https' --tlsv1.2 -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc.new
    # Docker publishes this fingerprint in its installation guide. A different
    # key would let someone else sign packages that run as root here.
    fingerprints="$(gpg --batch --show-keys --with-colons /etc/apt/keyrings/docker.asc.new | awk -F: '$1=="pub"{want=1} $1=="fpr"&&want{print $10; want=0}')"
    if [[ "$fingerprints" != 9DC858229FC7DD38854AE2D88D81803C0EBFCD88 ]]; then
        rm -f /etc/apt/keyrings/docker.asc.new
        echo "The Docker package key is not the published one; stopping." >&2
        exit 1
    fi
    chmod a+r /etc/apt/keyrings/docker.asc.new
    mv /etc/apt/keyrings/docker.asc.new /etc/apt/keyrings/docker.asc
fi

echo \
  "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu \
  $(. /etc/os-release && echo "${UBUNTU_CODENAME:-$VERSION_CODENAME}") stable" | \
  tee /etc/apt/sources.list.d/docker.list > /dev/null

apt-get update -y
apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin

systemctl enable docker
systemctl start docker

echo "===> [3/6] Configuring UFW Firewall..."
ufw default deny incoming
ufw default allow outgoing
ufw allow 22/tcp comment 'SSH'
ufw allow 80/tcp comment 'HTTP'
ufw allow 443/tcp comment 'HTTPS'
ufw --force enable

echo "===> [4/6] Setting up /opt/kredit deployment directory..."
install -d -m 0700 /opt/kredit/infra/environments/certs /opt/kredit/backups /opt/kredit/releases
# PostgreSQL reads its key as its own user inside the container, so it must be
# able to pass through this directory. It still cannot be listed.
install -d -m 0711 /opt/kredit/infra/environments/db-certs

echo "===> [5/6] Generating systemd service for Kredit stack..."
cat << 'EOF' > /etc/systemd/system/kredit.service
[Unit]
Description=Kredit Production Container Stack
Requires=docker.service
After=docker.service network-online.target
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
WorkingDirectory=/opt/kredit/infra/environments
# Deployments replace this command; see release.conf in deploy-production.sh.
ExecStart=/usr/bin/docker compose --env-file .env.production -f docker-compose.prod.yml up -d
ExecStop=/usr/bin/docker compose --env-file .env.production -f docker-compose.prod.yml stop
# Long enough for a first image pull and migrations, but not unlimited.
TimeoutStartSec=20min

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable kredit.service

echo "===> [6/6] VPS setup complete!"
echo "Next steps:"
echo "1. Place your Cloudflare Origin Certificate at:"
echo "   /opt/kredit/infra/environments/certs/origin.pem"
echo "   /opt/kredit/infra/environments/certs/origin.key"
echo "2. Copy env.production.example to /opt/kredit/infra/environments/.env.production"
echo "3. Copy env.runtime.example to .env.runtime and complete the runtime settings."
echo "4. Install PostgreSQL TLS certificates as described in the production guide."
echo "5. Run: cd /opt/kredit/infra/environments && docker compose --env-file .env.production -f docker-compose.prod.yml up -d --build"
echo "6. After the first release is deployed, copy env.backup.example to .env.backup, complete it, then schedule off-host backups:"
echo "   bash /opt/kredit/scripts/install-backup-schedule.sh kredit-api:<release>"
echo "7. Docker publishes ports 80 and 443 past UFW. If this server runs the standalone Caddy proxy, allow only Cloudflare in the provider firewall."
