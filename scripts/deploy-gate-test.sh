#!/usr/bin/env bash
# Proves which releases scripts/deploy-production.sh lets through. Everything it
# would contact is replaced by a stub; no server or GitHub request is made.
set -euo pipefail
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/repo/scripts"
cp "$root_dir/scripts/deploy-production.sh" "$work/repo/scripts/"
printf '#!/bin/sh\nexit "${STUB_EVIDENCE:-0}"\n' > "$work/repo/scripts/phase5-evidence-gate.sh"
printf '#!/bin/sh\nprintf "%%b" "$STUB_CHECKS"\n' > "$work/bin/gh"
# Reaching ssh means that the gate let the release through.
printf '#!/bin/sh\necho REACHED-SERVER >&2\nexit 9\n' > "$work/bin/ssh"
cp "$work/bin/ssh" "$work/bin/scp"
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

expect() { # expect <through|refused> <name> [VARIABLE=value ...]
  local want="$1" name="$2" got=refused output
  shift 2
  output="$(env PATH="$work/bin:$PATH" LEGAL_ENTITY_NAME=Test VPS_HOST=server.invalid "$@" bash scripts/deploy-production.sh 2>&1)" && got=finished
  if grep -q REACHED-SERVER <<<"$output"; then got=through; fi
  [[ "$got" == "$want" ]] || { printf 'FAIL %s: %s, expected %s\n%s\n' "$name" "$got" "$want" "$output" >&2; exit 1; }
  printf 'ok %s\n' "$name"
}
expect through 'reviewed release' 'STUB_CHECKS=success\nskipped\n'
expect refused 'failed check' 'STUB_CHECKS=success\nfailure\n'
expect refused 'unfinished check' 'STUB_CHECKS=success\npending\n'
expect refused 'no checks at all' STUB_CHECKS=
expect refused 'missing evidence' 'STUB_CHECKS=success\n' STUB_EVIDENCE=1
expect refused 'short override' DEPLOY_OVERRIDE_REASON=urgent
git commit -q --allow-empty -m unreviewed
expect refused 'commit that is not on main' 'STUB_CHECKS=success\n'
expect through 'explained emergency' 'DEPLOY_OVERRIDE_REASON=Restoring service after an outage'
