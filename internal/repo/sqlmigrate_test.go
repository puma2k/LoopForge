package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/migrations"

	"github.com/go-sql-driver/mysql"
)

func TestLoadSQLMigrationsOrderedByFilename(t *testing.T) {
	files, err := loadSQLMigrations(migrations.SQL)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 40 {
		t.Fatalf("expected embedded numbered migrations, got %d", len(files))
	}
	for i := 1; i < len(files); i++ {
		if files[i-1].Name >= files[i].Name {
			t.Fatalf("migrations not sorted: %q then %q", files[i-1].Name, files[i].Name)
		}
	}
	// Ties share a numeric prefix and order by the full filename.
	var sevens []string
	for _, f := range files {
		if strings.HasPrefix(f.Name, "007_") {
			sevens = append(sevens, f.Name)
		}
	}
	if len(sevens) < 2 {
		t.Fatalf("expected multiple 007_* migrations, got %v", sevens)
	}
	if sevens[0] != "007_bot_interactions.sql" || sevens[1] != "007_notification_reports.sql" {
		t.Fatalf("007 tie order = %v", sevens)
	}
	raw, err := migrations.SQL.ReadFile("001_run_obs_generated_columns.sql")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	want := hex.EncodeToString(sum[:])
	found := false
	for _, f := range files {
		if f.Version == "001_run_obs_generated_columns.sql" {
			found = true
			if f.Checksum != want {
				t.Fatalf("001 checksum = %s want %s", f.Checksum, want)
			}
		}
	}
	if !found {
		t.Fatal("missing 001_run_obs_generated_columns.sql")
	}
}

func TestAutoMigrateSQLEnabled(t *testing.T) {
	t.Setenv(envAutoMigrate, "")
	if !autoMigrateSQLEnabled() {
		t.Fatal("default should be enabled")
	}
	t.Setenv(envAutoMigrate, "false")
	if autoMigrateSQLEnabled() {
		t.Fatal("false should disable")
	}
	t.Setenv(envAutoMigrate, "0")
	if autoMigrateSQLEnabled() {
		t.Fatal("0 should disable")
	}
	t.Setenv(envAutoMigrate, "true")
	if !autoMigrateSQLEnabled() {
		t.Fatal("true should enable")
	}
}

func TestObsoleteSQLMigration(t *testing.T) {
	for _, v := range []string{
		"014_assistant_group_followups.sql",
		"015_sop_handoff_jobs.sql",
		"017_bot_sop_controls.sql",
		"031_generic_backend_openssh.sql",
		"041_native_sandbox_inline_assets.sql",
	} {
		if !obsoleteSQLMigration(v) {
			t.Fatalf("%s should be obsolete", v)
		}
	}
	if obsoleteSQLMigration("041_project_join_requests.sql") {
		t.Fatal("041_project_join_requests should still run")
	}
	if obsoleteSQLMigration("001_run_obs_generated_columns.sql") {
		t.Fatal("001 is not obsolete")
	}
}

func mysqlTestDSN(t *testing.T, envKey, defaultDB string) string {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv(envKey))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("AGENTFLOW_SQLMIGRATE_TEST_DSN"))
	}
	if dsn == "" && defaultDB != "" {
		base := strings.TrimSpace(os.Getenv("AGENTFLOW_TEST_MYSQL_DSN"))
		if base != "" {
			cfg, err := mysql.ParseDSN(base)
			if err == nil {
				cfg.DBName = defaultDB
				cfg.MultiStatements = true
				dsn = cfg.FormatDSN()
			}
		}
	}
	if dsn == "" {
		t.Skip("set AGENTFLOW_SQLMIGRATE_TEST_DSN or AGENTFLOW_TEST_MYSQL_DSN for MySQL migration tests")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MultiStatements = true
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	if cfg.Params["charset"] == "" {
		cfg.Params["charset"] = "utf8mb4"
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	return cfg.FormatDSN()
}

func resetMySQLDatabase(t *testing.T, dsn string) {
	t.Helper()
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DBName == "" {
		t.Fatal("DSN must name a disposable database")
	}
	dbName := cfg.DBName
	cfg.DBName = ""
	cfg.MultiStatements = true
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + dbName + "`"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + dbName + "` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatal(err)
	}
}

func openMigratedStore(t *testing.T, dsn string) *Store {
	t.Helper()
	t.Setenv("AGENTFLOW_MYSQL_DSN", dsn)
	t.Setenv(envAutoMigrate, "true")
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func countSchemaMigrations(t *testing.T, s *Store) int {
	t.Helper()
	var n int64
	if err := s.DB.Table(schemaMigrationsTable).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func hasGeneratedObsColumns(t *testing.T, s *Store) bool {
	t.Helper()
	sqlDB, err := s.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	adapter, err := columnExists(ctx, sqlDB, "run_telemetry", "adapter")
	if err != nil {
		t.Fatal(err)
	}
	level, err := columnExists(ctx, sqlDB, "run_logs", "level")
	if err != nil {
		t.Fatal(err)
	}
	return adapter && level
}

func TestIsBenignAlreadyAppliedSQLError(t *testing.T) {
	if !isBenignAlreadyAppliedSQLError(&mysql.MySQLError{Number: 1060, Message: "Duplicate column name 'adapter'"}) {
		t.Fatal("1060 should be benign")
	}
	if !isBenignAlreadyAppliedSQLError(&mysql.MySQLError{Number: 1061, Message: "Duplicate key name"}) {
		t.Fatal("1061 should be benign")
	}
	if !isBenignAlreadyAppliedSQLError(&mysql.MySQLError{Number: 1050, Message: "Table already exists"}) {
		t.Fatal("1050 should be benign")
	}
	// 042_skill_bodies_to_files deliberately raises 1062 to block boot; must not
	// be treated as "already applied" or schema_migrations would lie.
	if isBenignAlreadyAppliedSQLError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'Migration 042 blocked by preflight'"}) {
		t.Fatal("1062 must not be benign")
	}
	if isBenignAlreadyAppliedSQLError(errors.New("other failure")) {
		t.Fatal("unrelated errors must not be benign")
	}
	// String fallback (no *mysql.MySQLError): narrow matches only.
	if !isBenignAlreadyAppliedSQLError(errors.New("Error 1060: Duplicate column name 'adapter'")) {
		t.Fatal("duplicate column string should be benign")
	}
	if !isBenignAlreadyAppliedSQLError(errors.New("Error 1050: Table 'foo' already exists")) {
		t.Fatal("table already exists string should be benign")
	}
	if isBenignAlreadyAppliedSQLError(errors.New("resource already exists")) {
		t.Fatal("bare already exists must not be benign")
	}
}

func TestSQLMigrationHasSchemaDetector(t *testing.T) {
	if !sqlMigrationHasSchemaDetector("001_run_obs_generated_columns.sql") {
		t.Fatal("001 should have a schema detector")
	}
	if !sqlMigrationHasSchemaDetector("042_run_artifacts_content_mediumtext.sql") {
		t.Fatal("042 mediumtext should have a schema detector")
	}
	if sqlMigrationHasSchemaDetector("023_role_prompt.sql") {
		t.Fatal("023 is a catalog rewrite without a schema detector")
	}
	if sqlMigrationHasSchemaDetector("042_skill_bodies_to_files.sql") {
		t.Fatal("042 skill bodies has no schema detector")
	}
}

func TestResolveSQLMigrationActionLegacyBaseline(t *testing.T) {
	// Without a live DB, only obsolete + detector-less paths are exercised with
	// a nil querier via the pure branches that do not touch SQL.
	if action, err := resolveSQLMigrationAction(context.Background(), nil, sqlMigrationFile{Version: "014_assistant_group_followups.sql"}, true); err != nil || action != sqlMigrationBaseline {
		t.Fatalf("obsolete under legacy = %v %v", action, err)
	}
	if action, err := resolveSQLMigrationAction(context.Background(), nil, sqlMigrationFile{Version: "023_role_prompt.sql"}, true); err != nil || action != sqlMigrationBaseline {
		t.Fatalf("catalog rewrite under legacy = %v %v want baseline", action, err)
	}
	if action, err := resolveSQLMigrationAction(context.Background(), nil, sqlMigrationFile{Version: "023_role_prompt.sql"}, false); err != nil || action != sqlMigrationApply {
		t.Fatalf("catalog rewrite on fresh = %v %v want apply", action, err)
	}
}

func TestSQLMigrateFreshDatabase(t *testing.T) {
	dsn := mysqlTestDSN(t, "AGENTFLOW_SQLMIGRATE_FRESH_DSN", "loopforge_fresh")
	resetMySQLDatabase(t, dsn)

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	s := openMigratedStore(t, dsn)
	if !hasGeneratedObsColumns(t, s) {
		t.Fatal("fresh Open should install run_telemetry.adapter and run_logs.level")
	}
	files, err := loadSQLMigrations(migrations.SQL)
	if err != nil {
		t.Fatal(err)
	}
	got := countSchemaMigrations(t, s)
	if got != len(files) {
		t.Fatalf("schema_migrations rows = %d want %d", got, len(files))
	}
	var contentType string
	if err := s.DB.Raw(`
SELECT DATA_TYPE FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = 'run_artifacts' AND column_name = 'content'`).Scan(&contentType).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(contentType, "mediumtext") {
		t.Fatalf("run_artifacts.content type = %q want mediumtext", contentType)
	}
	out := buf.String()
	// GORM creates mediumtext on blank DBs; that must NOT trigger legacy baseline.
	if strings.Contains(out, "baselining historical migrations") {
		t.Fatalf("fresh DB must APPLY migrations, not legacy-baseline:\n%s", out)
	}
	if !strings.Contains(out, "applied 023_role_prompt.sql") {
		t.Fatalf("fresh DB should APPLY detector-less migrations (e.g. 023), got:\n%s", out)
	}
}

func TestSQLMigrateExistingBaseline(t *testing.T) {
	dsn := mysqlTestDSN(t, "AGENTFLOW_SQLMIGRATE_BASELINE_DSN", "loopforge_baseline")
	resetMySQLDatabase(t, dsn)
	t.Setenv(envAutoMigrate, "false")
	t.Setenv("AGENTFLOW_MYSQL_DSN", dsn)
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a pre-runner deployment: GORM tables exist, 001+042 already applied
	// by hand, schema_migrations does not.
	sqlDB, err := s.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	raw001, err := migrations.SQL.ReadFile("001_run_obs_generated_columns.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(string(raw001)); err != nil {
		t.Fatal(err)
	}
	raw042, err := migrations.SQL.ReadFile("042_run_artifacts_content_mediumtext.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(string(raw042)); err != nil {
		t.Fatal(err)
	}
	s.Close()

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	s = openMigratedStore(t, dsn)
	if !hasGeneratedObsColumns(t, s) {
		t.Fatal("baselined Open lost generated columns")
	}
	files, err := loadSQLMigrations(migrations.SQL)
	if err != nil {
		t.Fatal(err)
	}
	if got := countSchemaMigrations(t, s); got != len(files) {
		t.Fatalf("schema_migrations rows = %d want %d", got, len(files))
	}
	out := buf.String()
	if !strings.Contains(out, "baselined 001_run_obs_generated_columns.sql") {
		t.Fatalf("expected 001 baseline log, got:\n%s", out)
	}
	if !strings.Contains(out, "baselined 042_run_artifacts_content_mediumtext.sql") &&
		!strings.Contains(out, "applied 042_run_artifacts_content_mediumtext.sql") {
		// 042 may no-op via its own guard then still be recorded as applied;
		// accepting either baselined (detector) or applied (script no-op).
		t.Fatalf("expected 042 recorded, got:\n%s", out)
	}
}

func TestSQLMigrateExistingCatalogBaseline(t *testing.T) {
	dsn := mysqlTestDSN(t, "AGENTFLOW_SQLMIGRATE_CATALOG_DSN", "loopforge_catalog_baseline")
	resetMySQLDatabase(t, dsn)
	t.Setenv(envAutoMigrate, "false")
	t.Setenv("AGENTFLOW_MYSQL_DSN", dsn)
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := s.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	// Schema fingerprints of a DB that already ran 001 + 042 mediumtext.
	raw001, err := migrations.SQL.ReadFile("001_run_obs_generated_columns.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(string(raw001)); err != nil {
		t.Fatal(err)
	}
	raw042, err := migrations.SQL.ReadFile("042_run_artifacts_content_mediumtext.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(string(raw042)); err != nil {
		t.Fatal(err)
	}
	// Catalog already past 033/038/043: has an Open MR node and LOOP naming.
	// A naive re-run of 023 would overwrite this payload with the old SOP graph.
	const upgradedPayload = `{"Workflow":{"version":1,"id":"generic-backend-delivery","name":"Generic Backend Delivery LOOP","nodes":[{"id":"clarify"},{"id":"design"},{"id":"implement"},{"id":"review"},{"id":"test"},{"id":"accept"},{"id":"mr"},{"id":"deliver"}],"edges":[{"id":"e-5","source":"accept","target":"mr"},{"id":"e-6","source":"mr","target":"deliver"}]},"Agents":[{"id":"generic-backend-delivery-mr","prompt":"post-038/043 host credentials and LOOP stage docs"}]}`
	if _, err := sqlDB.Exec(`
INSERT INTO generic_templates (id, name, payload, updated_at)
VALUES ('generic-backend-delivery', 'Generic Backend Delivery LOOP', ?, UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE name = VALUES(name), payload = VALUES(payload), updated_at = VALUES(updated_at)`, upgradedPayload); err != nil {
		t.Fatal(err)
	}
	s.Close()

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	s = openMigratedStore(t, dsn)
	var name, payload string
	if err := s.DB.Raw(`SELECT name, payload FROM generic_templates WHERE id = ?`, "generic-backend-delivery").Row().Scan(&name, &payload); err != nil {
		t.Fatal(err)
	}
	if name != "Generic Backend Delivery LOOP" {
		t.Fatalf("catalog name rewritten: %q", name)
	}
	if !strings.Contains(payload, `"id":"mr"`) && !strings.Contains(payload, `"id": "mr"`) {
		t.Fatalf("Open MR node missing after boot; catalog was rewritten:\n%s", payload)
	}
	if !strings.Contains(payload, "post-038/043 host credentials and LOOP stage docs") {
		t.Fatalf("upgraded MR prompt rewritten:\n%s", payload)
	}
	files, err := loadSQLMigrations(migrations.SQL)
	if err != nil {
		t.Fatal(err)
	}
	if got := countSchemaMigrations(t, s); got != len(files) {
		t.Fatalf("schema_migrations rows = %d want %d", got, len(files))
	}
	out := buf.String()
	if !strings.Contains(out, "baselining historical migrations") {
		t.Fatalf("expected legacy baseline log, got:\n%s", out)
	}
	if strings.Contains(out, "applied 023_role_prompt.sql") {
		t.Fatalf("023 must not re-apply on upgraded catalog:\n%s", out)
	}
	s.Close()

	buf.Reset()
	log.SetOutput(&buf)
	s = openMigratedStore(t, dsn)
	if !strings.Contains(buf.String(), "nothing pending") {
		t.Fatalf("expected second-boot no-op, got:\n%s", buf.String())
	}
}

func TestSQLMigrateSecondBootNoop(t *testing.T) {
	dsn := mysqlTestDSN(t, "AGENTFLOW_SQLMIGRATE_NOOP_DSN", "loopforge_noop")
	resetMySQLDatabase(t, dsn)
	s := openMigratedStore(t, dsn)
	first := countSchemaMigrations(t, s)
	s.Close()

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	s = openMigratedStore(t, dsn)
	if got := countSchemaMigrations(t, s); got != first {
		t.Fatalf("second boot changed schema_migrations %d → %d", first, got)
	}
	if !strings.Contains(buf.String(), "nothing pending") {
		t.Fatalf("expected no-op log, got:\n%s", buf.String())
	}
}

func TestSQLMigrateConcurrentRunners(t *testing.T) {
	dsn := mysqlTestDSN(t, "AGENTFLOW_SQLMIGRATE_CONCURRENT_DSN", "loopforge_concurrent")
	resetMySQLDatabase(t, dsn)

	// Pre-create schema without SQL migrations so concurrent Open calls race
	// on the first apply.
	t.Setenv(envAutoMigrate, "false")
	t.Setenv("AGENTFLOW_MYSQL_DSN", dsn)
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	t.Setenv(envAutoMigrate, "true")
	const workers = 8
	start := make(chan struct{})
	var wait sync.WaitGroup
	var failures atomic.Int64
	stores := make([]*Store, workers)
	for i := 0; i < workers; i++ {
		wait.Add(1)
		go func(i int) {
			defer wait.Done()
			<-start
			st, err := Open(dsn)
			if err != nil {
				failures.Add(1)
				t.Errorf("worker %d: %v", i, err)
				return
			}
			stores[i] = st
		}(i)
	}
	close(start)
	wait.Wait()
	defer func() {
		for _, st := range stores {
			if st != nil {
				st.Close()
			}
		}
	}()
	if failures.Load() != 0 {
		t.Fatalf("%d concurrent Open failures", failures.Load())
	}
	files, err := loadSQLMigrations(migrations.SQL)
	if err != nil {
		t.Fatal(err)
	}
	for i, st := range stores {
		if st == nil {
			continue
		}
		if got := countSchemaMigrations(t, st); got != len(files) {
			t.Fatalf("worker %d schema_migrations = %d want %d", i, got, len(files))
		}
	}
	sqlDB, err := stores[0].DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	var versions int
	if err := sqlDB.QueryRow(`SELECT COUNT(DISTINCT version) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != len(files) {
		t.Fatalf("distinct versions = %d want %d (double-apply?)", versions, len(files))
	}
}
