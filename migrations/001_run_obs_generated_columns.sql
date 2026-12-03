-- 001: MySQL generated-column baseline for run observability tables
--
-- Background: run_telemetry / run_logs store the whole event body as a JSON
-- payload, but the run-detail telemetry filters (internal/repo/runs.go
-- adapterSQLFilter) and analytics coverage aggregation
-- (internal/repo/analytics.go queryAnalyticsCoverage) reference the generated
-- columns adapter / level directly on MySQL. Historically these were created
-- by migrations/schema.sql auto-run at startup; after the 2026-09 cleanup
-- (migrations removed from the startup path) the baseline must be applied
-- manually, hence this script.
--
-- Notes:
-- - MySQL only; sqlite/in-memory tests fall back to in-code JSON parsing
--   (isMySQL() branch).
-- - Adding STORED generated columns on a large table rebuilds the table; ops
--   should pick a maintenance window.
-- - Idempotent: each ALTER runs only when the column is absent
--   (information_schema check). Safe to replay on a fully-migrated database.
-- - gorm AutoMigrate does not know about this script: apply it after the
--   schema exists; AutoMigrate will not drop existing generated columns.

SET @loopforge_obs_ddl = (
  SELECT IF(COUNT(*) = 0,
    'ALTER TABLE run_telemetry ADD COLUMN adapter VARCHAR(255) GENERATED ALWAYS AS (COALESCE(NULLIF(JSON_UNQUOTE(JSON_EXTRACT(payload, ''$.source.adapter'')), ''''), ''unknown'')) STORED, ADD KEY idx_run_telemetry_run_adapter (run_id, adapter)',
    'DO 0')
  FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'run_telemetry' AND column_name = 'adapter'
);
PREPARE loopforge_obs_stmt FROM @loopforge_obs_ddl;
EXECUTE loopforge_obs_stmt;
DEALLOCATE PREPARE loopforge_obs_stmt;

SET @loopforge_obs_ddl = (
  SELECT IF(COUNT(*) = 0,
    'ALTER TABLE run_logs ADD COLUMN level VARCHAR(32) GENERATED ALWAYS AS (COALESCE(NULLIF(JSON_UNQUOTE(JSON_EXTRACT(payload, ''$.level'')), ''''), ''info'')) STORED, ADD KEY idx_run_logs_run_level (run_id, level)',
    'DO 0')
  FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'run_logs' AND column_name = 'level'
);
PREPARE loopforge_obs_stmt FROM @loopforge_obs_ddl;
EXECUTE loopforge_obs_stmt;
DEALLOCATE PREPARE loopforge_obs_stmt;
