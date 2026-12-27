#!/usr/bin/env bash
set -euo pipefail

# A mutable tag is not a pin. `actions/checkout@v4` and `golang:1.26.10-alpine`
# both resolve to whatever the publisher last pushed, so a compromised or
# simply changed upstream lands in a build that signs financial artefacts
# without any change to this repository.
#
# The repository already knows this: the audit workflows pin actions by commit
# SHA, and ci.yml checksum-verifies the golangci-lint binary it downloads -
# with a comment explaining why. That rigour just was not applied everywhere.
#
# This gate is a ratchet. Everything still unpinned is listed in the baseline;
# anything not in the baseline fails, and an entry that has been pinned must be
# removed from the baseline. The list can only shrink.
#
# To resolve a pin (needs network):
#   action: gh api repos/<owner>/<repo>/git/ref/tags/<tag> --jq .object.sha
#   image:  docker buildx imagetools inspect <image>:<tag> --format '{{.Manifest.Digest}}'

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"
baseline="docs/compliance/supply-chain-unpinned-baseline.txt"
[[ -s "$baseline" ]] || { printf 'Baseline is missing: %s\n' "$baseline" >&2; exit 1; }

actual="$(mktemp)"; expected="$(mktemp)"
trap 'rm -f "$actual" "$expected"' EXIT

{
  # GitHub Actions referenced by anything other than a 40-character commit SHA.
  grep -rhoE '^[[:space:]]*(-[[:space:]]*)?uses:[[:space:]]*[^ ]+' .github/workflows/*.yml 2>/dev/null \
    | sed -E 's/^[[:space:]]*(-[[:space:]]*)?uses:[[:space:]]*//' \
    | grep -vE '@[0-9a-f]{40}$' \
    | sed 's/^/action /' || true
  # Every image that a build, a workflow or a Compose file can pull.
  {
    # FROM in any case and after --platform, minus the names of earlier stages.
    for file in infra/containers/Dockerfile.*; do
      awk '
        tolower($1) == "from" {
          image = $2; if (image ~ /^--/) image = $3
          if (!(image in stage)) print image
          for (i = 3; i < NF; i++) if (tolower($i) == "as") stage[$(i + 1)] = 1
        }
        toupper($1) == "COPY" || toupper($1) == "RUN" {
          for (i = 2; i <= NF; i++) {
            image = ""
            if ($i ~ /^--from=/) image = substr($i, 8)
            else if ($i ~ /^--mount=/ && match($i, /from=[^,]+/)) image = substr($i, RSTART + 5, RLENGTH - 5)
            if (image != "" && image !~ /^[0-9]+$/ && !(image in stage)) print image
          }
        }
        /^# *syntax=/ { sub(/^# *syntax=/, ""); print $1 }
      ' "$file"
    done
    # image: in workflow services and Compose files. A tag with a variable, or a
    # kredit- image, is built from this repository.
    grep -hoE '^[[:space:]]*(image|container):[[:space:]]*[^ #{]+' .github/workflows/*.yml docker-compose*.yml infra/environments/docker-compose*.yml \
      | sed -E "s/^[[:space:]]*[a-z]+:[[:space:]]*//; s/[\"']//g" | grep -vE '^kredit-(api|worker|web):' || true
    # Images named on a "docker run" line, whose arguments span several lines:
    # any registry/name:tag or known image word inside a workflow script.
    grep -hoE '(^|[[:space:]])(([a-z0-9.-]+/)+[a-z0-9._-]+|postgres|redis|caddy|node|golang|alpine|ubuntu|debian|python|busybox|nginx):[A-Za-z0-9][A-Za-z0-9._-]*(@sha256:[0-9a-f]{64})?([[:space:]]|$)' .github/workflows/*.yml \
      | sed -E 's/[[:space:]]//g' || true
  } | grep -vE '@sha256:[0-9a-f]{64}$' | sed 's/^/image /' || true
} | sort -u > "$actual"

{ grep -vE '^\s*(#|$)' "$baseline" || true; } | sort -u > "$expected"

if ! diff -u "$expected" "$actual" > /dev/null; then
  printf 'Supply-chain pinning changed.\n\n' >&2
  printf '+ lines are newly unpinned references. Pin them by commit SHA or image digest.\n' >&2
  printf -- '- lines are references now pinned; remove them from %s.\n\n' "$baseline" >&2
  diff -u "$expected" "$actual" >&2 || true
  exit 1
fi
printf 'Supply-chain pinning matches the baseline (%s unpinned reference(s) remaining).\n' "$(grep -c . "$actual" || true)"
