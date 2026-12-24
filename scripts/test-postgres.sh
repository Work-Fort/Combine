#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# Runs every package whose tests use COMBINE_TEST_POSTGRES_DSN on PostgreSQL,
# each in an empty database of its own: some tests migrate down and up again,
# which would break packages running beside them. Fails if a test skips itself
# because the variable is missing.
#
# COMBINE_TEST_POSTGRES_DSN must be a postgres:// URL whose role may create
# databases. Its own database is only connected to, never changed.
set -euo pipefail

: "${COMBINE_TEST_POSTGRES_DSN:?set it to a postgres:// URL of a server to test on}"

# go test -exec calls the script again like this for each test binary.
if [ "${1:-}" = in-own-database ]; then
  shift
  server=$COMBINE_TEST_POSTGRES_DSN
  db="combine_unit_$(basename "$1" .test)_$$"
  query=
  [[ "$server" != *\?* ]] || query="?${server#*\?}"
  base=${server%%\?*}
  psql -qX -v ON_ERROR_STOP=1 -d "$server" -c "CREATE DATABASE \"$db\""
  trap 'psql -qX -d "$server" -c "DROP DATABASE \"$db\" WITH (FORCE)"' EXIT
  # The database is thrown away, so commits need not wait for the disk.
  psql -qX -v ON_ERROR_STOP=1 -d "$server" -c "ALTER DATABASE \"$db\" SET synchronous_commit = off"
  COMBINE_TEST_POSTGRES_DSN="${base%/*}/$db$query" "$@"
  exit
fi

# Without the query, which holds slashes when it names a socket directory.
[[ "${COMBINE_TEST_POSTGRES_DSN%%\?*}" =~ ^postgres(ql)?://[^/]+/[^/]+$ ]] || {
  echo "COMBINE_TEST_POSTGRES_DSN must look like postgres://user:password@host:port/database" >&2
  exit 1
}

cd "$(dirname "${BASH_SOURCE[0]}")/.."
mapfile -t packages < <(git grep -l --untracked COMBINE_TEST_POSTGRES_DSN -- '*.go' | xargs -r dirname | sort -u | sed 's|^|./|')
[ "${#packages[@]}" -gt 0 ] || { echo "no package uses COMBINE_TEST_POSTGRES_DSN" >&2; exit 1; }
printf 'Testing on PostgreSQL: %s\n' "${packages[*]}"

log=$(mktemp)
trap 'rm -f "$log"' EXIT
# The sqlite halves of these tests run with the other unit tests (mise run test).
go test -v -race -skip '/^sqlite$' -count=1 -exec "$PWD/scripts/test-postgres.sh in-own-database" "${packages[@]}" | tee "$log"

if grep -n 'COMBINE_TEST_POSTGRES_DSN' "$log" >&2; then
  echo "the tests above were skipped: COMBINE_TEST_POSTGRES_DSN did not reach them" >&2
  exit 1
fi
