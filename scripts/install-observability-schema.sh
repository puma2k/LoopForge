#!/usr/bin/env bash
# Optional operator check for the Compose database after base tables exist.
# Platform boot applies migrations/001_run_obs_generated_columns.sql
# automatically (schema_migrations). This script only verifies the generated
# columns are present and prints a hint when they are not.
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/docker-access.sh

mysql_query() {
  docker_access compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" exec mysql --batch --skip-column-names -u loopforge loopforge'
}

missing=0
for entry in 'run_telemetry adapter' 'run_logs level'; do
  read -r table_name column_name <<< "$entry"
  column_count="$(printf "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='%s' AND column_name='%s';\n" "$table_name" "$column_name" | mysql_query)"
  if [[ "$column_count" == '1' ]]; then
    printf 'Already installed: %s.%s\n' "$table_name" "$column_name"
    continue
  fi
  printf 'Missing: %s.%s (restart the platform so boot applies migrations/001_run_obs_generated_columns.sql)\n' "$table_name" "$column_name" >&2
  missing=1
done
if [[ "$missing" -ne 0 ]]; then
  exit 1
fi
