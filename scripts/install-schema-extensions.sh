#!/usr/bin/env bash
# Apply starter catalog seed data after the platform is healthy.
# Numbered SQL under migrations/*.sql (including observability generated
# columns from 001, catalog graph updates from 033/038/043, and
# run_artifacts.content MEDIUMTEXT from 042) is applied automatically at
# platform boot via schema_migrations. This script only replays
# migrations/seed/*.sql (INSERT IGNORE starter catalog / welcome project).
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/docker-access.sh

cat migrations/seed/*.sql \
  | docker_access compose exec -T mysql sh -c 'MYSQL_PWD="$MYSQL_PASSWORD" mysql -u loopforge loopforge'
