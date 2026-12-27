#!/usr/bin/env bash
# Deploy one committed backend release through the production Compose stack.
# Forward-only migrations are never automatically rolled back after failure.
set -euo pipefail
umask 077

repo_root="$(git rev-parse --show-toplevel)"
cd "$repo_root"
if [[ -n "$(git status --porcelain)" ]]; then
  printf 'Commit or remove local changes before deploying an identifiable release.\n' >&2
  exit 1
fi
: "${LEGAL_ENTITY_NAME:?Set the approved public operator name}"
VPS_HOST="${VPS_HOST:-117.55.235.58}"
VPS_USER="${VPS_USER:-root}"
API_URL="${API_URL:-https://api.kredit.ng}"
BASE_URL="${BASE_URL:-https://kredit.ng}"
SSH_KEY="${SSH_KEY:-ssh/kredit_prod}"
[[ "$VPS_HOST" =~ ^[A-Za-z0-9.-]+$ && "$VPS_USER" =~ ^[a-z_][a-z0-9_-]*$ ]] || exit 1
revision="$(git rev-parse HEAD)"
# A release is the reviewed main branch with passing checks and launch evidence.
# An emergency can override this, but only with a written reason that names its
# incident and is kept with the release.
#
# This script runs on the operator's machine, so it cannot enforce approval by a
# second person or keep a log its operator cannot edit. That needs protection
# rules on the GitHub side; see required_checks below for what it does confirm.
validate_reason() { # validate_reason <variable name> <value>
  # Byte-wise matching: only printable ASCII can reach the tab-separated log.
  local LC_ALL=C name="$1" value="$2"
  local reference='^[A-Z][A-Z0-9]{1,9}-[0-9]{1,8}(-[0-9]{1,8})?: ([^ ].*)$' words='[A-Za-z]{2,}[^A-Za-z]+[A-Za-z]{2,}[^A-Za-z]+[A-Za-z]{2,}'
  if [[ "$value" == *[![:print:]]* ]]; then
    printf '%s must be one line of printable ASCII, without tabs or control characters.\n' "$name" >&2
    return 1
  fi
  if [[ ! "$value" =~ $reference ]] || (( ${#BASH_REMATCH[2]} < 20 )) || [[ ! "${BASH_REMATCH[2]}" =~ $words ]]; then
    printf '%s must be an incident reference and an explanation of at least 20 characters, for example "INC-2026-014: Restoring service after an outage".\n' "$name" >&2
    return 1
  fi
}
override="${DEPLOY_OVERRIDE_REASON:-}"
# Accepts one release without a working off-host backup schedule.
backup_waiver="${DEPLOY_BACKUP_WAIVER_REASON:-}"
if [[ -n "$backup_waiver" ]]; then validate_reason DEPLOY_BACKUP_WAIVER_REASON "$backup_waiver"; fi
if [[ -n "$override" ]]; then
  validate_reason DEPLOY_OVERRIDE_REASON "$override"
  printf 'WARNING: release checks skipped for %s: %s\n' "$revision" "$override" >&2
else
  git fetch --quiet origin main
  if [[ "$revision" != "$(git rev-parse FETCH_HEAD)" ]]; then
    printf 'Deploy only the current origin/main commit, or set DEPLOY_OVERRIDE_REASON.\n' >&2
    exit 1
  fi
  command -v gh >/dev/null 2>&1 || { printf 'The GitHub CLI (gh) is required to confirm that checks passed.\n' >&2; exit 1; }
  # The jobs that run on every push to main: ci.yml, product-audit.yml
  # and audit-infrastructure.yml. Each must exist and have succeeded; skipped or neutral is not a pass for these.
  # deploy-gate-test.sh fails when this list and the workflows differ.
  required_checks=(verify product-regression terraform)
  checks="$(gh api --paginate "repos/{owner}/{repo}/commits/$revision/check-runs?per_page=100" \
    --jq '.check_runs[] | [.app.slug // "unknown", .status, .conclusion // "none", .name] | @tsv')"
  statuses="$(gh api --paginate "repos/{owner}/{repo}/commits/$revision/status?per_page=100" \
    --jq '.statuses[] | [.state, .context] | @tsv')"
  gate_ok=1
  passed=$'\n'
  while IFS=$'\t' read -r app status conclusion name; do
    [[ -n "$app" ]] || continue
    # Every other check must also have finished without failing.
    if [[ "$status" != completed || ! "$conclusion" =~ ^(success|neutral|skipped)$ ]]; then
      printf 'Check "%s" is %s (%s).\n' "$name" "$status" "$conclusion" >&2
      gate_ok=0
    fi
    for required in "${required_checks[@]}"; do
      [[ "$name" == "$required" && "$app" == github-actions ]] || continue
      if [[ "$conclusion" == success ]]; then
        passed+="$name"$'\n'
      else
        printf 'Required check "%s" did not succeed (%s).\n' "$name" "$conclusion" >&2
        gate_ok=0
      fi
    done
  done <<<"$checks"
  for required in "${required_checks[@]}"; do
    if [[ "$passed" != *$'\n'"$required"$'\n'* ]]; then
      printf 'Required check "%s" has no successful run.\n' "$required" >&2
      gate_ok=0
    fi
  done
  while IFS=$'\t' read -r state context; do
    [[ -n "$state" && "$state" != success ]] || continue
    printf 'Commit status "%s" is %s.\n' "$context" "$state" >&2
    gate_ok=0
  done <<<"$statuses"
  if (( ! gate_ok )); then
    printf 'Checks for %s have not all passed on GitHub.\n' "$revision" >&2
    exit 1
  fi
  ./scripts/phase5-evidence-gate.sh
fi
release="$(date -u +%Y%m%dT%H%M%SZ)-${revision:0:12}"
work_dir="$(mktemp -d)"
upload=''
cleanup() {
  # A failed copy or a refused release must not leave source on the server.
  if [[ -n "$upload" ]]; then
    ssh -n "${ssh_args[@]}" "$remote" "rm -rf -- $upload" ||
      printf 'Could not confirm removal of %s on the server. Remove it by hand.\n' "$upload" >&2
  fi
  rm -rf "$work_dir"
}
trap cleanup EXIT
git archive --format=tar.gz --output="$work_dir/source.tar.gz" HEAD
if command -v sha256sum >/dev/null 2>&1; then
  archive_hash="$(sha256sum "$work_dir/source.tar.gz" | cut -d ' ' -f 1)"
else
  archive_hash="$(shasum -a 256 "$work_dir/source.tar.gz" | cut -d ' ' -f 1)"
fi
ssh_args=(-o BatchMode=yes -o ConnectTimeout=10)
if [[ -f "$SSH_KEY" ]]; then ssh_args+=(-i "$SSH_KEY"); fi
remote="${VPS_USER}@${VPS_HOST}"
new_upload="$(ssh "${ssh_args[@]}" "$remote" 'umask 077; mkdir -p /opt/kredit/releases; mktemp -d /opt/kredit/releases/upload-XXXXXXXX')"
[[ "$new_upload" =~ ^/opt/kredit/releases/upload-[A-Za-z0-9]+$ ]] || exit 1
upload="$new_upload"
scp "${ssh_args[@]}" "$work_dir/source.tar.gz" "$remote:$upload/source.tar.gz"
# The server returns this when the release is live but a follow-up step failed.
# It must not be a status that docker, psql or ssh can return by themselves.
incomplete=90
printf -v remote_command 'bash -s -- %q %q %q %q %q %q %q %q' "$upload" "$release" "$revision" "$archive_hash" "$API_URL" "$override" "$backup_waiver" "$incomplete"
remote_status=0
ssh "${ssh_args[@]}" "$remote" "$remote_command" <<'REMOTE' || remote_status=$?
set -euo pipefail
umask 077
upload=$1 release=$2 revision=$3 archive_hash=$4 api_url=$5 override=$6 backup_waiver=$7 incomplete=$8
service_unit=/etc/systemd/system/kredit.service
saved_unit=/opt/kredit/kredit.service.unit
release_dir="/opt/kredit/releases/$release"
rollback_dir="$release_dir/rollback"
# created: this run made release_dir. staged: its recovery artifacts are complete.
# cutover: writers are stopped. migrated: the schema may have changed.
# live: the new release is serving. selected: a reboot would start it.
created=0 staged=0 cutover=0 migrated=0 live=0 selected=0
# While masked, the unit path is a link to /dev/null and the real unit is saved
# elsewhere, so unmasking alone would leave the server without a unit.
print_unit_steps() {
  printf '  systemctl unmask kredit.service\n' >&2
  if [[ -f "$saved_unit" ]]; then printf '  mv %s %s\n' "$saved_unit" "$service_unit" >&2; fi
  printf '  systemctl daemon-reload\n  systemctl enable kredit.service\n' >&2
}
on_exit() {
  result=$?
  rm -rf -- "$upload"
  if (( result == 0 || result == incomplete )); then return; fi
  if (( live )); then
    printf 'Release %s is live and was left running, but its setup did not finish.\n' "$release" >&2
    if (( selected )); then
      printf 'Automatic start after a reboot is not confirmed. Fix the error above, then run:\n' >&2
      print_unit_steps
    else
      printf 'Automatic start stays off because it would still select the previous release. Fix the error above and deploy again; do not unmask kredit.service before that.\n' >&2
    fi
    printf 'Also confirm the backup schedule: bash %s/scripts/install-backup-schedule.sh kredit-api:%s\n' "$release_dir" "$release" >&2
  elif (( cutover )); then
    "${compose[@]}" stop api worker || true
    printf 'The API and worker are stopped, and automatic start stays off until a deployment succeeds.\nPreferred recovery: deploy a corrected release. It restores automatic start itself.\n' >&2
    if (( migrated )); then
      printf 'Migrations were started. Start the previous release only after confirming that it works with the current schema.\n' >&2
    else
      printf 'No migration was started, so the previous release still matches the schema.\n' >&2
    fi
    printf 'To start the previous release (%s) by hand, run:\n' "$previous_dir" >&2
    print_unit_steps
    # The unit stays active after its command exits, so "start" would do nothing.
    printf '  systemctl restart kredit.service\n' >&2
  fi
  if (( staged )); then
    printf 'Deployment failed. Recovery artifacts: %s. No schema rollback was attempted.\n' "$rollback_dir" >&2
  else
    cd /
    if (( created )); then rm -rf -- "$release_dir"; fi
    printf 'Deployment failed before anything was changed. The staged release was removed.\n' >&2
  fi
}
trap on_exit EXIT
exec 9>/opt/kredit/deploy.lock
flock -n 9 || { printf 'Another deployment is active.\n' >&2; exit 1; }
printf '%s  %s\n' "$archive_hash" "$upload/source.tar.gz" | sha256sum --check --status
mkdir "$release_dir"
created=1
tar -xzf "$upload/source.tar.gz" -C "$release_dir"
mv "$upload/source.tar.gz" "$release_dir/source.tar.gz"
rmdir "$upload"

config_dir=/opt/kredit/infra/environments
for name in .env.production .env.runtime certs db-certs; do
  [[ -e "$config_dir/$name" ]] || { printf 'Missing production configuration: %s\n' "$name" >&2; exit 1; }
  # Git archives must never contain deployment secrets or certificate material.
  [[ ! -e "$release_dir/infra/environments/$name" ]] || { printf 'Release contains private deployment configuration.\n' >&2; exit 1; }
  ln -s "$config_dir/$name" "$release_dir/infra/environments/$name"
done
# Find a missing backup configuration now, not after the interruption.
if [[ ! -f "$config_dir/.env.backup" && -z "$backup_waiver" ]]; then
  printf 'Off-host backups are not configured: create %s/.env.backup from env.backup.example, or set DEPLOY_BACKUP_WAIVER_REASON.\n' "$config_dir" >&2
  exit 1
fi
cd "$release_dir/infra/environments"
export APP_BUILD_VERSION="$release" APP_BUILD_REVISION="$revision" KREDIT_BACKUP_DIR=/opt/kredit/backups
printf 'APP_VERSION=%s\nAPP_REVISION=%s\n' "$release" "$revision" > env.release
# Each staged release owns its image tags. A failed build must never replace
# tags used by the still-running release or its reboot configuration.
cat > docker-compose.release.yml <<IMAGES
services:
  api:
    image: kredit-api:$release
  migrate:
    image: kredit-api:$release
  worker:
    image: kredit-worker:$release
IMAGES
compose=(docker compose --env-file .env.production -f docker-compose.prod.yml -f docker-compose.release.yml)
mkdir "$rollback_dir"
previous_dir=/opt/kredit
if [[ -L /opt/kredit/current ]]; then previous_dir="$(readlink -f /opt/kredit/current)"; fi
printf '%s\n' "$previous_dir" > "$rollback_dir/previous-directory"
for service in api worker; do
  # Include stopped containers: a failed cutover leaves them stopped, and the
  # corrected release must still be able to follow it.
  container="$("${compose[@]}" ps -aq "$service" | head -n 1)"
  [[ -n "$container" ]] || { printf 'This upgrade requires an existing %s container.\n' "$service" >&2; exit 1; }
  previous_image="$(docker inspect --format '{{.Image}}' "$container")"
  docker image tag "$previous_image" "kredit-$service:rollback-$release"
  printf '%s\n' "$previous_image" > "$rollback_dir/$service.image"
done
# What the previous release ran with. Its secrets stay in the shared directory.
for name in docker-compose.prod.yml docker-compose.release.yml env.release; do
  if [[ -f "$previous_dir/infra/environments/$name" ]]; then
    cp "$previous_dir/infra/environments/$name" "$rollback_dir/previous-$name"
  fi
done
if [[ -f /etc/systemd/system/kredit.service.d/release.conf ]]; then
  cp /etc/systemd/system/kredit.service.d/release.conf "$rollback_dir/previous-release.conf"
fi
# After an earlier failed cutover, only the saved copy is the real unit.
if [[ -f "$service_unit" && ! -L "$service_unit" ]]; then
  cp "$service_unit" "$rollback_dir/previous-kredit.service"
elif [[ -f "$saved_unit" ]]; then
  cp "$saved_unit" "$rollback_dir/previous-kredit.service"
fi
cp docker-compose.prod.yml "$rollback_dir/new-compose.yml"
printf '%s\n' "$revision" > "$release_dir/revision"
printf '%s\n' "$archive_hash" > "$release_dir/source.sha256"
if [[ -n "$override" ]]; then
  printf '%s\t%s\t%s\n' "$(date -u +%FT%TZ)" "$revision" "$override" | tee "$release_dir/override" >> /opt/kredit/deploy-overrides.log
fi
if [[ -n "$backup_waiver" ]]; then
  printf '%s\t%s\tbackup waiver: %s\n' "$(date -u +%FT%TZ)" "$revision" "$backup_waiver" | tee "$release_dir/backup-waiver" >> /opt/kredit/deploy-overrides.log
fi
staged=1
# Always build from this exact archive. Both targets share the build stage,
# which also produces the migrator embedded in the API image.
"${compose[@]}" build --pull api worker
api_image="$(docker image inspect "kredit-api:$release" --format '{{.Id}}')"
worker_image="$(docker image inspect "kredit-worker:$release" --format '{{.Id}}')"
for image in "$api_image" "$worker_image"; do
  [[ "$(docker image inspect "$image" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}')" == "$revision" ]] || exit 1
done

# Stop application writers before the snapshot and forward-only migrations.
# If anything fails after this boundary, leave writers stopped for recovery.
cutover=1
# A reboot during or after a failed cutover must not start the previous release
# on the migrated database. A runtime mask would not survive that reboot.
if [[ -f "$service_unit" && ! -L "$service_unit" ]]; then
  mv "$service_unit" "$saved_unit"
fi
systemctl mask kredit.service
"${compose[@]}" stop api worker
# This script arrives on standard input; "run" would otherwise consume the rest.
"${compose[@]}" run --rm --no-deps backup < /dev/null > "$rollback_dir/backup.manifest"
grep -Eq '^backup=/backups/kredit-[A-Za-z0-9-]+/backup.dump(\.age)?$' "$rollback_dir/backup.manifest"
grep -Eq '^checksum=/backups/kredit-[A-Za-z0-9-]+/backup.dump(\.age)?\.sha256$' "$rollback_dir/backup.manifest"
migrated=1
"${compose[@]}" run --rm --no-deps migrate < /dev/null
"${compose[@]}" run --rm --no-deps role-init < /dev/null
"${compose[@]}" up -d --no-deps --no-build --wait --wait-timeout 180 api worker
for service in api worker; do
  container="$("${compose[@]}" ps -q "$service")"
  expected="$api_image"
  if [[ "$service" == worker ]]; then expected="$worker_image"; fi
  [[ -n "$container" && "$(docker inspect --format '{{.Image}}' "$container")" == "$expected" ]] || exit 1
  [[ "$(docker inspect --format '{{.State.Health.Status}}' "$container")" == healthy ]] || exit 1
done
# Healthy means only that the process answers. Ready means that the database and
# every configured provider work, so require it before this release is recorded.
ready=0
for _ in {1..12}; do
  if curl --fail --silent --show-error --max-time 10 -o /dev/null http://127.0.0.1:8080/api/v1/readyz; then ready=1; break; fi
  sleep 5
done
(( ready )) || { printf 'The API is running but not ready. See %s/api/v1/readyz.\n' "$api_url" >&2; exit 1; }
# The release is serving. Nothing after this point may stop it again.
live=1
cutover=0
# Reboot uses the same release and retained configuration. Prior source and
# image IDs remain available for a reviewed, schema-compatible rollback.
ln -s "$release_dir" "/opt/kredit/current-$release"
mv -Tf "/opt/kredit/current-$release" /opt/kredit/current
mkdir -p /etc/systemd/system/kredit.service.d
cat > /etc/systemd/system/kredit.service.d/release.conf <<'UNIT'
[Service]
WorkingDirectory=/opt/kredit/current/infra/environments
ExecStart=
ExecStart=/usr/bin/docker compose --env-file .env.production -f docker-compose.prod.yml -f docker-compose.release.yml up -d --no-build
ExecStop=
ExecStop=/usr/bin/docker compose --env-file .env.production -f docker-compose.prod.yml -f docker-compose.release.yml stop
UNIT
selected=1
systemctl unmask kredit.service
if [[ -f "$saved_unit" ]]; then mv "$saved_unit" "$service_unit"; fi
systemctl daemon-reload
if [[ -f "$service_unit" ]]; then systemctl enable kredit.service; fi
problems=0
# Refresh the optional ingress wherever it is installed, including when stopped.
if ! caddy="$("${compose[@]}" --profile standalone ps -aq caddy)"; then
  printf 'WARNING: the Caddy state could not be read, so Caddy was not refreshed.\n' >&2
  problems=1
elif [[ -n "$caddy" ]] && ! "${compose[@]}" --profile standalone up -d --no-deps --no-build --wait --wait-timeout 60 caddy; then
  printf 'WARNING: Caddy did not start. Run from %s: %s --profile standalone up -d --no-deps --no-build caddy\n' "$PWD" "${compose[*]}" >&2
  problems=1
fi
if ! bash "$release_dir/scripts/install-backup-schedule.sh" "kredit-api:$release"; then
  printf 'WARNING: the off-host backup schedule is not active. See docs/runbooks/backup-restore.md.\n' >&2
  if [[ -n "$backup_waiver" ]]; then
    printf 'Accepted for this release: %s\n' "$backup_waiver" >&2
  else
    problems=1
  fi
fi
printf 'Verified API and worker release %s (%s). Recovery artifacts: %s\n' "$release" "$revision" "$rollback_dir"
if (( problems )); then exit "$incomplete"; fi
REMOTE
if (( remote_status != 0 && remote_status != incomplete )); then exit "$remote_status"; fi
upload=''
if (( remote_status == incomplete )); then
  printf 'Release %s is live, but a follow-up step failed; see the warnings above.\n' "$release" >&2
fi
BASE_URL="$BASE_URL" API_URL="$API_URL" LEGAL_ENTITY_NAME="$LEGAL_ENTITY_NAME" ./scripts/post-deploy-check.sh
printf 'Backend release %s deployed and checked.\n' "$release"
# A live release with, for example, no off-host backups is not a finished deployment.
exit "$remote_status"
