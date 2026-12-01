-- 002: Knowledge base integration (lightcloud kb) baseline tables
--
-- Background: the sidebar Knowledge Base module stores platform-level upstream
-- connections (address, MCP token, per-project knowledge source scope) and
-- distilled entries awaiting human review before write-back to the knowledge
-- base.
--
-- Notes:
-- - gorm incremental migration (autoMigrateIncremental) also creates these
--   two tables; this script is for ops to apply manually under a read-only
--   DDL account or when tables must be pre-created. Re-runnable.
-- - knowledge_settings.token is the upstream Bearer token in its own column;
--   the payload must not contain credentials.

CREATE TABLE IF NOT EXISTS knowledge_settings (
  id         VARCHAR(64) NOT NULL PRIMARY KEY,
  payload    JSON NULL,
  token      TEXT NULL,
  updated_at DATETIME(3) NULL
) DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS knowledge_submissions (
  id          VARCHAR(64) NOT NULL PRIMARY KEY,
  project_id  VARCHAR(64) NULL,
  run_id      VARCHAR(64) NULL,
  artifact_id VARCHAR(64) NULL,
  status      VARCHAR(32) NULL,
  payload     JSON NULL,
  created_at  DATETIME(3) NULL,
  updated_at  DATETIME(3) NULL,
  KEY idx_knowledge_submissions_project (project_id),
  KEY idx_knowledge_submissions_run (run_id),
  KEY idx_knowledge_submissions_artifact (artifact_id),
  KEY idx_knowledge_submissions_status (status)
) DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
