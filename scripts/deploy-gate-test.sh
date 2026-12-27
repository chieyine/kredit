#!/usr/bin/env bash
# Proves which releases scripts/deploy-production.sh lets through, and what it
# leaves behind when a deployment fails. Everything it would contact is replaced
# by a stub; no server or GitHub request is made.
set -euo pipefail
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$work"' EXIT
fail() { printf 'FAIL %s\n' "$1" >&2; [[ -z "${output:-}" ]] || printf '%s\n' "$output" >&2; exit 1; }

# The required checks must be exactly the jobs that GitHub runs for a push to
# main. A job reports its key as the check name unless it has a name or matrix.
main_jobs="$(for file in "$root_dir"/.github/workflows/*.yml; do
  awk '
    /^[a-z]/ { section = $1; event = "" }
    section == "on:" && /^  [a-z_]+:/ { event = $1 }
    section == "on:" && event == "push:" && /^    branches:.*[^a-z0-9-]main[^a-z0-9-]/ { main = 1 }
    section == "on:" && event == "push:" && /^    paths/ { main = 0 }
    section == "jobs:" && main && /^  [A-Za-z0-9_-]+:/ { sub(/:.*/, ""); sub(/^ +/, ""); print }
    section == "jobs:" && main && /^    (name|strategy|uses):/ { print "renamed-job-in-" FILENAME }
  ' "$file"
done | sort)"
required="$(sed -n 's/^  required_checks=(\(.*\))$/\1/p' "$root_dir/scripts/deploy-production.sh" | tr ' ' '\n' | sort)"
[[ -n "$required" && "$required" == "$main_jobs" ]] ||
  fail "required_checks ($(echo $required)) must be the jobs that run on main ($(echo $main_jobs))"
printf 'ok required checks match the workflows\n'

mkdir -p "$work/bin" "$work/repo/scripts" "$work/repo/infra/environments"
cp "$root_dir/scripts/deploy-production.sh" "$work/repo/scripts/"
printf '#!/bin/sh\nexit "${STUB_EVIDENCE:-0}"\n' > "$work/repo/scripts/phase5-evidence-gate.sh"
printf '#!/bin/sh\necho POST-DEPLOY-CHECK\n' > "$work/repo/scripts/post-deploy-check.sh"
printf '#!/bin/sh\nexit "${STUB_BACKUP:-0}"\n' > "$work/repo/scripts/install-backup-schedule.sh"
printf 'services: {}\n' > "$work/repo/infra/environments/docker-compose.prod.yml"
printf 'APP_VERSION=development\n' > "$work/repo/infra/environments/env.release"
cat > "$work/bin/gh" <<'STUB'
#!/bin/sh
# Prints what the script's --jq filters produce for each endpoint.
case "$*" in
  *"/check-runs?"*) printf '%b' "$STUB_CHECKS" ;;
  *"/status?"*) printf '%b' "${STUB_STATUSES:-success\tVercel\n}" ;;
  *) exit 1 ;;
esac
STUB
# Reaching ssh means that the gate let the release through. With STUB_SERVER the
# "server" is a directory, and its system paths are rewritten to be inside it.
cat > "$work/bin/ssh" <<'STUB'
#!/bin/bash
[[ -n "${STUB_SERVER:-}" ]] || { echo REACHED-SERVER >&2; exit 9; }
to_server() { sed -e "s#/opt/kredit#$STUB_SERVER/opt/kredit#g" -e "s#/etc/systemd#$STUB_SERVER/etc/systemd#g"; }
command="$(printf '%s' "${!#}" | to_server)"
case "$command" in
  'bash -s'*) to_server | PATH="$STUB_SERVER/bin:$PATH" bash -c "$command" ;;
  *mktemp*) bash -c "$command" | sed "s#$STUB_SERVER##" ;;
  *) bash -c "$command" ;;
esac
STUB
cat > "$work/bin/scp" <<'STUB'
#!/bin/bash
[[ -n "${STUB_SERVER:-}" ]] || { echo REACHED-SERVER >&2; exit 9; }
[[ -z "${STUB_SCP_FAIL:-}" ]] || exit 1
source="${*: -2:1}" target="${!#}"
cp "$source" "$STUB_SERVER${target#*:}"
STUB
chmod +x "$work/bin/"* "$work/repo/scripts/"*
cd "$work/repo"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
git init -q -b main .
git config user.name test
git config user.email test@example.test
git add -A
git commit -qm first
git clone -q --bare . "$work/origin.git"
git remote add origin "$work/origin.git"

deploy() { # deploy [VARIABLE=value ...]; sets output and status
  status=0
  output="$(env PATH="$work/bin:$PATH" LEGAL_ENTITY_NAME=Test VPS_HOST=server.invalid SSH_KEY=/nonexistent "$@" bash scripts/deploy-production.sh 2>&1)" || status=$?
}
expect() { # expect <through|refused> <name> [VARIABLE=value ...]
  local want="$1" name="$2" got=refused
  shift 2
  deploy "$@"
  if (( status == 0 )); then got=finished; fi
  if grep -q REACHED-SERVER <<<"$output"; then got=through; fi
  [[ "$got" == "$want" ]] || fail "$name: $got, expected $want"
  printf 'ok %s\n' "$name"
}
run() { printf '%s\\tcompleted\\t%s\\t%s\\n' "${3:-github-actions}" "$2" "$1"; }
good="$(run verify success)$(run product-regression success)$(run terraform success)"
expect through 'reviewed release' "STUB_CHECKS=$good$(run extra skipped)"
expect refused 'failed check' "STUB_CHECKS=$good$(run extra failure)"
expect refused 'unfinished check' "STUB_CHECKS=${good}github-actions\\tin_progress\\tnone\\textra\\n"
expect refused 'no checks at all' STUB_CHECKS=
expect refused 'required check missing' "STUB_CHECKS=$(run verify success)"
expect refused 'only unrelated checks' "STUB_CHECKS=$(run extra success)$(run other success)"
expect refused 'required check skipped' "STUB_CHECKS=$(run verify skipped)$(run product-regression success)$(run terraform success)"
expect refused 'required check neutral' "STUB_CHECKS=$(run verify success)$(run product-regression neutral)$(run terraform success)"
expect refused 'one of two required runs skipped' "STUB_CHECKS=$good$(run verify skipped)"
expect refused 'required check from another app' "STUB_CHECKS=$(run verify success other-app)$(run product-regression success)$(run terraform success)"
expect refused 'required check with a similar name' "STUB_CHECKS=$(run 'verify extra' success)$(run product-regression success)$(run terraform success)"
expect refused 'failed commit status' "STUB_CHECKS=$good" 'STUB_STATUSES=failure\tVercel\n'
expect through 'no commit statuses' "STUB_CHECKS=$good" 'STUB_STATUSES=\n'
expect refused 'missing evidence' "STUB_CHECKS=$good" STUB_EVIDENCE=1
emergency='INC-2026-014: Restoring service after an outage'
expect refused 'short override' DEPLOY_OVERRIDE_REASON=urgent
expect refused 'override without an incident' 'DEPLOY_OVERRIDE_REASON=Restoring service after an outage'
expect refused 'override with a short explanation' 'DEPLOY_OVERRIDE_REASON=INC-2026-014: outage'
expect refused 'override that explains nothing' 'DEPLOY_OVERRIDE_REASON=INC-2026-014: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
expect refused 'override with a tab' "DEPLOY_OVERRIDE_REASON=$emergency"$'\tforged column'
expect refused 'override with a line break' "DEPLOY_OVERRIDE_REASON=$emergency"$'\nforged line'
expect refused 'override with a carriage return' "DEPLOY_OVERRIDE_REASON=$emergency"$'\rforged'
expect refused 'override with an escape sequence' "DEPLOY_OVERRIDE_REASON=$emergency"$'\033[2K'
expect refused 'override with a hidden character' "DEPLOY_OVERRIDE_REASON=$emergency"$'\xe2\x80\xae'
expect refused 'malformed backup waiver' "STUB_CHECKS=$good" DEPLOY_BACKUP_WAIVER_REASON=later
git commit -q --allow-empty -m unreviewed
expect refused 'commit that is not on main' "STUB_CHECKS=$good"
expect through 'explained emergency' "DEPLOY_OVERRIDE_REASON=$emergency"

# From here the release script also runs its server half, against a directory.
server="$work/server"
units="$server/etc/systemd/system"
previous="$server/opt/kredit/releases/previous"
new_server() {
  rm -rf "$server"
  mkdir -p "$server/bin" "$server/opt/kredit/infra/environments" "$units/kredit.service.d" "$previous/infra/environments"
  local name
  for name in .env.production .env.runtime .env.backup certs db-certs; do : > "$server/opt/kredit/infra/environments/$name"; done
  for name in docker-compose.prod.yml docker-compose.release.yml env.release; do printf 'previous %s\n' "$name" > "$previous/infra/environments/$name"; done
  ln -s "$previous" "$server/opt/kredit/current"
  printf 'real unit\n' > "$units/kredit.service"
  printf 'previous drop-in\n' > "$units/kredit.service.d/release.conf"
  cat > "$server/bin/docker" <<'STUB'
#!/bin/bash
echo "$*" >> "$STUB_SERVER/docker.log"
if [[ "$1" == compose ]]; then
  # Like the real command, "run" reads whatever standard input it is given.
  [[ " $* " != *' run '* ]] || cat > /dev/null
  [[ -z "${STUB_DOCKER_FAIL:-}" || " $* " != *" $STUB_DOCKER_FAIL"* ]] || exit 1
  case " $* " in
    *' backup '*) printf 'backup=/backups/kredit-20260101T000000Z-abc123/backup.dump%s\nchecksum=/backups/kredit-20260101T000000Z-abc123/backup.dump%s.sha256\n' "${STUB_AGE:-}" "${STUB_AGE:-}" ;;
    *' ps '*caddy*) [[ " $* " != *' -aq '* ]] || printf '%s' "${STUB_CADDY:-}" ;;
    *' ps '*) echo "${!#}" ;;
  esac
  exit 0
fi
case "$*" in
  *image.revision*) git -C "$STUB_REPO" rev-parse HEAD ;;
  *Health*) echo healthy ;;
  'image inspect kredit-'*) name="${3#kredit-}"; echo "${name%%:*}" ;;
  'inspect --format {{.Image}} '*) echo "${!#}" ;;
esac
STUB
  cat > "$server/bin/systemctl" <<'STUB'
#!/bin/bash
unit="$STUB_SERVER/etc/systemd/system/kredit.service"
echo "$*" >> "$STUB_SERVER/systemctl.log"
case "$1" in
  mask) [[ ! -e "$unit" || -L "$unit" ]] || exit 1; ln -sfn /dev/null "$unit" ;;
  unmask) if [[ -L "$unit" ]]; then rm "$unit"; fi ;;
esac
[[ "$1" != "${STUB_SYSTEMCTL_FAIL:-}" ]]
STUB
  # Only the GNU options that macOS lacks.
  cat > "$server/bin/mv" <<'STUB'
#!/bin/bash
if [[ "$1" == -Tf ]]; then rm -f "$3"; set -- "$2" "$3"; fi
exec /bin/mv "$@"
STUB
  printf '#!/bin/bash\nread -r want file\n[[ -n "$want" && -s "$file" && -z "${STUB_HASH_FAIL:-}" ]]\n' > "$server/bin/sha256sum"
  printf '#!/bin/bash\nexit "${STUB_LOCKED:-0}"\n' > "$server/bin/flock"
  printf '#!/bin/bash\nexit "${STUB_NOT_READY:-0}"\n' > "$server/bin/curl"
  printf '#!/bin/bash\nexit 0\n' > "$server/bin/sleep"
  chmod +x "$server/bin/"*
}
check() { [[ "$1" == "$2" ]] || fail "$name: got '$1', expected '$2'"; }
says() { grep -qF -- "$1" <<<"$output" || fail "$name: output lacks '$1'"; }
silent() { ! grep -qF -- "$1" <<<"$output" || fail "$name: output contains '$1'"; }
stops() { grep -c ' stop api worker$' "$server/docker.log" || true; }
release_count() { find "$server/opt/kredit/releases" -mindepth 1 -maxdepth 1 ! -name previous | wc -l | tr -d ' '; }
on_server() { # on_server <name> <expected status> [VARIABLE=value ...]
  name="$1"
  local want="$2"
  shift 2
  deploy STUB_SERVER="$server" STUB_REPO="$work/repo" "DEPLOY_OVERRIDE_REASON=$emergency" "$@"
  check "$status" "$want"
  check "$(find "$server/opt/kredit/releases" -name 'upload-*' | wc -l | tr -d ' ')" 0
}
unit_restored() { check "$(cat "$units/kredit.service")" 'real unit'; [[ ! -L "$units/kredit.service" && ! -e "$server/opt/kredit/kredit.service.unit" ]] || fail "$name: unit is still masked"; }
# Runs the printed unit commands, exactly as an operator would paste them.
follow_printed_steps() {
  local step
  while IFS= read -r step; do
    PATH="$server/bin:$PATH" STUB_SERVER="$server" bash -c "$step" || fail "$name: printed step failed: $step"
  done < <(grep -E '^  (systemctl|mv) ' <<<"$output")
}

new_server
on_server 'complete deployment' 0
unit_restored
says POST-DEPLOY-CHECK
release="$(readlink "$server/opt/kredit/current")"
[[ "$release" != "$previous" ]] || fail "$name: current release did not change"
for file in docker-compose.prod.yml docker-compose.release.yml env.release; do
  check "$(cat "$release/rollback/previous-$file")" "previous $file"
done
check "$(cat "$release/rollback/previous-release.conf")" 'previous drop-in'
check "$(cat "$release/rollback/previous-kredit.service")" 'real unit'
check "$(awk -F '\t' '{ print NF ":" $3 }' "$server/opt/kredit/deploy-overrides.log")" "3:$emergency"
printf 'ok complete deployment keeps the previous configuration\n'

new_server
on_server 'encrypted pre-deployment backup' 0 STUB_AGE=.age
printf 'ok %s\n' "$name"

new_server
on_server 'failed copy' 1 STUB_SCP_FAIL=1
check "$(release_count)" 0
new_server
on_server 'corrupt archive' 1 STUB_HASH_FAIL=1
check "$(release_count)" 0
new_server
on_server 'concurrent deployment' 1 STUB_LOCKED=1
check "$(release_count)" 0
new_server
rm "$server/opt/kredit/infra/environments/.env.runtime"
on_server 'missing configuration' 1
check "$(release_count)" 0
[[ ! -e "$server/docker.log" && -e "$server/opt/kredit/infra/environments/.env.production" ]] || fail "$name: touched the server"
printf 'ok refused deployments leave no source on the server\n'

new_server
on_server 'failure before migration' 1 'STUB_DOCKER_FAIL=run --rm --no-deps backup'
says 'No migration was started'
new_server
on_server 'failure during migration' 1 'STUB_DOCKER_FAIL=run --rm --no-deps migrate'
check "$(stops)" 2
says 'Migrations were started'
[[ -L "$units/kredit.service" ]] || fail "$name: a reboot could start the previous release"
check "$(readlink "$server/opt/kredit/current")" "$previous"
follow_printed_steps
unit_restored
check "$(tail -n 3 "$server/systemctl.log" | tr '\n' ,)" 'daemon-reload,enable kredit.service,restart kredit.service,'
printf 'ok printed recovery steps restore the unit\n'

new_server
on_server 'failure during migration' 1 'STUB_DOCKER_FAIL=run --rm --no-deps migrate'
rm "$server/docker.log"
sleep 1 # Release names have one-second resolution.
on_server 'corrected release after a failure' 0
unit_restored
check "$(cat "$(readlink "$server/opt/kredit/current")/rollback/previous-kredit.service")" 'real unit'
printf 'ok corrected release restores the unit itself\n'

new_server
on_server 'unit cannot be enabled' 1 STUB_SYSTEMCTL_FAIL=enable
check "$(stops)" 1
says 'is live and was left running'
silent 'restart kredit.service'
new_server
on_server 'unit cannot be unmasked' 1 STUB_SYSTEMCTL_FAIL=unmask
check "$(stops)" 1
follow_printed_steps
unit_restored
printf 'ok late unit failures leave the live release running\n'

new_server
on_server 'backup schedule fails' 90 STUB_BACKUP=1
check "$(stops)" 1
unit_restored
says POST-DEPLOY-CHECK
says 'backup schedule is not active'
new_server
on_server 'backup schedule failure is waived' 0 STUB_BACKUP=1 'DEPLOY_BACKUP_WAIVER_REASON=OPS-12: Bucket access arrives tomorrow morning'
grep -q 'backup waiver: OPS-12: Bucket' "$server/opt/kredit/deploy-overrides.log" || fail "$name: waiver was not recorded"
new_server
rm "$server/opt/kredit/infra/environments/.env.backup"
on_server 'backups were never configured' 1
[[ ! -e "$server/docker.log" ]] || fail "$name: stopped the service first"
printf 'ok inactive off-host backups fail the deployment\n'

new_server
on_server 'stopped Caddy container' 0 STUB_CADDY=container
grep -q -- '--profile standalone up .* caddy$' "$server/docker.log" || fail "$name: was skipped"
new_server
on_server 'Caddy does not start' 90 STUB_CADDY=container 'STUB_DOCKER_FAIL=--profile standalone up'
check "$(stops)" 1
unit_restored
printf 'ok Caddy is refreshed when stopped, and its failure is reported\n'
