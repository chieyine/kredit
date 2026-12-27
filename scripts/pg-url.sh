#!/usr/bin/env bash
# Shared helpers for scripts that receive a PostgreSQL connection URL.
# Works in the stock PostgreSQL image, so it needs nothing but bash.

# pg_with_url <url> <tool> [arguments...]
# Runs psql, pg_dump or pg_restore against the URL without putting its password
# on the command line, where every local user can read it.
pg_with_url() (
  url="$1"; shift
  if [[ "$url" =~ [?\&]password= ]]; then
    printf 'Put the database password in the user part of the URL, not in its options.\n' >&2
    exit 1
  fi
  authority="${url#*://}"; authority="${authority%%[/?#]*}"
  if [[ "$authority" == *@*@* ]]; then
    printf 'Percent-encode the special characters in the database password.\n' >&2
    exit 1
  fi
  if [[ "$url" =~ ^(postgres(ql)?://[^:@/?#]*):([^@/?#]*)@(.*)$ ]]; then
    password="${BASH_REMATCH[3]}"
    url="${BASH_REMATCH[1]}@${BASH_REMATCH[4]}"
    # Percent-decoding: "%40" becomes "@". Backslashes must stay literal.
    password="${password//\\/\\\\}"
    printf -v PGPASSWORD '%b' "${password//%/\\x}"
    export PGPASSWORD
  fi
  "$@" --dbname="$url"
)

# pg_require_local <url> <purpose>
# Destructive and test-only scripts must never reach a shared server because a
# shell still has its URL. KREDIT_TEST_DATABASE_HOST names one other host.
pg_require_local() {
  local url="$1" purpose="$2" host rest
  rest="${url#*://}"
  rest="${rest%%[/?#]*}"
  host="${rest##*@}"
  if [[ "$host" == \[*\]* ]]; then host="${host#\[}"; host="${host%%\]*}"; else host="${host%%:*}"; fi
  # An option can replace the host that is written in the URL.
  if [[ "$url" != postgres*://* || "$url" =~ [?\&](host|hostaddr|service)= ]]; then
    printf '%s needs a plain postgres:// URL.\n' "$purpose" >&2
    return 1
  fi
  case "$host" in
    localhost|127.0.0.1|::1) return 0 ;;
  esac
  if [[ -n "$host" && "$host" == "${KREDIT_TEST_DATABASE_HOST:-}" ]]; then return 0; fi
  printf '%s is allowed only on this computer, not on "%s". For an isolated test server, set KREDIT_TEST_DATABASE_HOST to its exact host name.\n' "$purpose" "$host" >&2
  return 1
}

# pg_target <url> prints the server, port and database that a URL names.
pg_target() {
  local rest="${1#*://}" authority path
  authority="${rest%%[/?#]*}"; authority="${authority##*@}"
  path="${rest#*/}"; path="${path%%[?#]*}"
  case "$authority" in
    \[*\]|\[*\]:*|*:*) ;;
    *) authority="$authority:5432" ;;
  esac
  [[ "$authority" == \[*\] ]] && authority="$authority:5432"
  authority="${authority/#127.0.0.1:/localhost:}"; authority="${authority/#\[::1\]:/localhost:}"
  printf '%s/%s\n' "$authority" "$path"
}
