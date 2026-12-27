#!/usr/bin/env bash
# Install or refresh the off-host backup job from a built API image.
# Run as root on the server: install-backup-schedule.sh kredit-api:<release>
set -euo pipefail
umask 077
image="${1:?Usage: install-backup-schedule.sh <api image>}"
source_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
settings=/opt/kredit/infra/environments/.env.backup

install -d -m 0755 /opt/kredit/bin
install -d -m 0700 /opt/kredit/offsite-backups
container="$(docker create "$image")"
trap 'docker rm "$container" >/dev/null' EXIT
docker cp "$container:/app/kredit-backup" /opt/kredit/bin/kredit-backup.new
chmod 0755 /opt/kredit/bin/kredit-backup.new
mv -f /opt/kredit/bin/kredit-backup.new /opt/kredit/bin/kredit-backup
install -m 0644 "$source_dir/infra/systemd/kredit-backup.service" "$source_dir/infra/systemd/kredit-backup-failed.service" "$source_dir/infra/systemd/kredit-backup.timer" /etc/systemd/system/
systemctl daemon-reload
# The deployment creates this lock; a server that was never deployed to has none.
touch /opt/kredit/deploy.lock

if [[ ! -f "$settings" ]]; then
  printf 'Off-host backups are NOT running: create %s from env.backup.example, then run this again.\n' "$settings" >&2
  exit 1
fi
chmod 0600 "$settings"
systemctl enable --now kredit-backup.timer
systemctl list-timers kredit-backup.timer --no-pager
