package repo

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"agentflow/migrations"

	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

const (
	schemaMigrationsTable = "schema_migrations"
	sqlMigrationLockName  = "loopforge_schema_migrations"
	sqlMigrationLockWait  = 120 // seconds
	envAutoMigrate        = "AGENTFLOW_AUTO_MIGRATE"
)

// schemaMigrationRow tracks one applied or baselined numbered SQL migration.
type schemaMigrationRow struct {
	Version   string    `gorm:"column:version;primaryKey;size:255"`
	AppliedAt time.Time `gorm:"column:applied_at;not null"`
	Checksum  string    `gorm:"column:checksum;size:64;not null"`
}

func (schemaMigrationRow) TableName() string { return schemaMigrationsTable }

type sqlMigrationFile struct {
	Name     string // basename, e.g. 001_run_obs_generated_columns.sql
	Version  string // full filename; ties (007_*/016_*/…) ordered by this
	Checksum string
	SQL      string
}

// sqlDBTX is satisfied by *sql.DB and *sql.Conn so lock + migrate share one
// MySQL session (GET_LOCK is connection-scoped).
type sqlDBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// autoMigrateSQLEnabled reports whether numbered SQL migrations run at Open.
// Default is on; AGENTFLOW_AUTO_MIGRATE=false disables them.
func autoMigrateSQLEnabled() bool {
	raw := strings.TrimSpace(os.Getenv(envAutoMigrate))
	if raw == "" {
		return true
	}
	switch strings.ToLower(raw) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// applySQLMigrations applies embedded migrations/*.sql in filename order after
// GORM incremental DDL. It records each file in schema_migrations, holds a
// MySQL GET_LOCK on a dedicated connection so concurrent replicas do not race,
// and baselines migrations that are already effectively present so a
// fully-migrated DB never fails boot or rewrites catalog data.
func applySQLMigrations(db *gorm.DB) error {
	if db == nil || db.Dialector.Name() != "mysql" {
		return nil
	}
	files, err := loadSQLMigrations(migrations.SQL)
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("sql migrate db handle: %w", err)
	}
	if err := ensureSchemaMigrationsTable(sqlDB); err != nil {
		return err
	}

	ctx := context.Background()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("sql migrate conn: %w", err)
	}
	defer conn.Close()

	locked, err := acquireSQLMigrationLock(ctx, conn)
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("sql migrate: timed out waiting for GET_LOCK(" + sqlMigrationLockName + ")")
	}
	defer releaseSQLMigrationLock(ctx, conn)

	applied, err := loadAppliedSQLMigrations(ctx, conn)
	if err != nil {
		return err
	}
	legacyBaseline := false
	if len(applied) == 0 {
		legacyBaseline, err = hasPreexistingAppData(ctx, conn)
		if err != nil {
			return err
		}
		if legacyBaseline {
			log.Printf("sql migrate: empty schema_migrations on existing DB; baselining historical migrations")
		}
	}

	pending := 0
	for _, file := range files {
		if _, ok := applied[file.Version]; ok {
			continue
		}
		action, err := resolveSQLMigrationAction(ctx, conn, file, legacyBaseline)
		if err != nil {
			return err
		}
		switch action {
		case sqlMigrationBaseline:
			if err := recordSQLMigration(ctx, conn, file, time.Now().UTC()); err != nil {
				return err
			}
			log.Printf("sql migrate: baselined %s (already present)", file.Version)
			applied[file.Version] = file.Checksum
			pending++
		case sqlMigrationApply:
			if err := execSQLMigration(ctx, conn, file.SQL); err != nil {
				if isBenignAlreadyAppliedSQLError(err) {
					if recErr := recordSQLMigration(ctx, conn, file, time.Now().UTC()); recErr != nil {
						return recErr
					}
					log.Printf("sql migrate: baselined %s (already present)", file.Version)
					applied[file.Version] = file.Checksum
					pending++
					continue
				}
				return fmt.Errorf("sql migrate apply %s: %w", file.Version, err)
			}
			if err := recordSQLMigration(ctx, conn, file, time.Now().UTC()); err != nil {
				return err
			}
			log.Printf("sql migrate: applied %s", file.Version)
			applied[file.Version] = file.Checksum
			pending++
		}
	}
	if pending == 0 {
		log.Printf("sql migrate: nothing pending")
	}
	return nil
}

type sqlMigrationAction int

const (
	sqlMigrationBaseline sqlMigrationAction = iota
	sqlMigrationApply
)

func resolveSQLMigrationAction(ctx context.Context, db sqlDBTX, file sqlMigrationFile, legacyBaseline bool) (sqlMigrationAction, error) {
	if obsoleteSQLMigration(file.Version) {
		return sqlMigrationBaseline, nil
	}
	present, err := sqlMigrationEffectivelyApplied(ctx, db, file.Version)
	if err != nil {
		return 0, err
	}
	if present {
		return sqlMigrationBaseline, nil
	}
	// On a pre-runner deployment with empty schema_migrations, only re-run
	// migrations that have an explicit schema fingerprint saying they are
	// still missing. Catalog/data rewrites without a detector are baselined so
	// we never overwrite an upgraded or hand-edited public catalog.
	if legacyBaseline && !sqlMigrationHasSchemaDetector(file.Version) {
		return sqlMigrationBaseline, nil
	}
	return sqlMigrationApply, nil
}

func loadSQLMigrations(fsys fs.FS) ([]sqlMigrationFile, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list embedded migrations: %w", err)
	}
	var files []sqlMigrationFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		// Ignore non-numbered helpers if any appear beside NNN_*.sql.
		if len(name) < 4 || name[0] < '0' || name[0] > '9' {
			continue
		}
		raw, err := fs.ReadFile(fsys, path.Clean(name))
		if err != nil {
			return nil, fmt.Errorf("read embedded migration %s: %w", name, err)
		}
		sum := sha256.Sum256(raw)
		files = append(files, sqlMigrationFile{
			Name:     name,
			Version:  name,
			Checksum: hex.EncodeToString(sum[:]),
			SQL:      string(raw),
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func ensureSchemaMigrationsTable(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS schema_migrations (
  version VARCHAR(255) NOT NULL,
  applied_at DATETIME(3) NOT NULL,
  checksum CHAR(64) NOT NULL,
  PRIMARY KEY (version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
	if err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	return nil
}

func acquireSQLMigrationLock(ctx context.Context, conn *sql.Conn) (bool, error) {
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", sqlMigrationLockName, sqlMigrationLockWait).Scan(&got); err != nil {
		return false, fmt.Errorf("GET_LOCK: %w", err)
	}
	return got.Valid && got.Int64 == 1, nil
}

func releaseSQLMigrationLock(ctx context.Context, conn *sql.Conn) {
	var ignored sql.NullInt64
	_ = conn.QueryRowContext(ctx, "SELECT RELEASE_LOCK(?)", sqlMigrationLockName).Scan(&ignored)
}

func loadAppliedSQLMigrations(ctx context.Context, db sqlDBTX) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var version, checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			return nil, err
		}
		out[version] = checksum
	}
	return out, rows.Err()
}

func recordSQLMigration(ctx context.Context, db sqlDBTX, file sqlMigrationFile, at time.Time) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at, checksum) VALUES (?, ?, ?)`,
		file.Version, at.UTC(), file.Checksum,
	)
	if err != nil {
		return fmt.Errorf("record schema_migrations %s: %w", file.Version, err)
	}
	return nil
}

func execSQLMigration(ctx context.Context, db sqlDBTX, body string) error {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil
	}
	_, err := db.ExecContext(ctx, body)
	return err
}

// obsoleteSQLMigration lists scripts whose models were removed or that must
// never re-run on a current schema. They are recorded without executing.
func obsoleteSQLMigration(version string) bool {
	switch {
	case strings.HasPrefix(version, "014_"),
		strings.HasPrefix(version, "015_"),
		strings.HasPrefix(version, "017_"),
		// Legacy dockerfiles/environments catalog; removed by 041. 031 only
		// rewrote the old dockerfiles.generic-backend row.
		version == "031_generic_backend_openssh.sql",
		version == "041_native_sandbox_inline_assets.sql":
		return true
	default:
		return false
	}
}

// sqlMigrationHasSchemaDetector reports whether sqlMigrationEffectivelyApplied
// has a real fingerprint for this file (not the default "unknown → absent").
func sqlMigrationHasSchemaDetector(version string) bool {
	switch {
	case strings.HasPrefix(version, "001_"):
		return true
	case version == "042_run_artifacts_content_mediumtext.sql":
		return true
	default:
		return false
	}
}

func sqlMigrationEffectivelyApplied(ctx context.Context, db sqlDBTX, version string) (bool, error) {
	switch {
	case strings.HasPrefix(version, "001_"):
		adapter, err := columnExists(ctx, db, "run_telemetry", "adapter")
		if err != nil {
			return false, err
		}
		level, err := columnExists(ctx, db, "run_logs", "level")
		if err != nil {
			return false, err
		}
		return adapter && level, nil
	case version == "042_run_artifacts_content_mediumtext.sql":
		ok, err := columnDataType(ctx, db, "run_artifacts", "content", "mediumtext")
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
		// Table missing ⇒ GORM has not created it yet; let the script no-op via
		// its information_schema guard, or skip when the table is absent.
		exists, err := tableExists(ctx, db, "run_artifacts")
		if err != nil {
			return false, err
		}
		return !exists, nil
	default:
		return false, nil
	}
}

// hasPreexistingAppData detects a deployment that already had schema/data
// before schema_migrations existed. A blank GORM shell (fresh Open) has empty
// catalog/run tables and no 001 adapter fingerprint, so it returns false and
// all SQL migrations still apply.
//
// Intentionally does NOT treat run_artifacts.content=mediumtext as preexisting:
// GORM automigrate creates that column type on every fresh Open
// (runArtifactRow type:mediumtext), so using it would mis-classify blank DBs
// as legacy and baseline detector-less migrations instead of applying them.
// The 042 mediumtext migration still has its own schema detector.
func hasPreexistingAppData(ctx context.Context, db sqlDBTX) (bool, error) {
	adapter, err := columnExists(ctx, db, "run_telemetry", "adapter")
	if err != nil {
		return false, err
	}
	if adapter {
		return true, nil
	}
	for _, table := range []string{
		"generic_templates",
		"projects",
		"runs",
		"skills",
		"agents",
		"workflows",
	} {
		exists, err := tableExists(ctx, db, table)
		if err != nil {
			return false, err
		}
		if !exists {
			continue
		}
		var n int
		// Table names are a fixed whitelist above — never interpolate user input.
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+table+"`").Scan(&n); err != nil {
			return false, fmt.Errorf("count %s: %w", table, err)
		}
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}

func columnExists(ctx context.Context, db sqlDBTX, table, column string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, table, column).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("inspect %s.%s: %w", table, column, err)
	}
	return n > 0, nil
}

func columnDataType(ctx context.Context, db sqlDBTX, table, column, want string) (bool, error) {
	var dataType sql.NullString
	err := db.QueryRowContext(ctx, `
SELECT DATA_TYPE FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, table, column).Scan(&dataType)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s.%s type: %w", table, column, err)
	}
	return dataType.Valid && strings.EqualFold(dataType.String, want), nil
}

func tableExists(ctx context.Context, db sqlDBTX, table string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM information_schema.tables
WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' AND table_name = ?`, table).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	return n > 0, nil
}

func isBenignAlreadyAppliedSQLError(err error) bool {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		switch me.Number {
		case 1050, // table already exists
			1060, // duplicate column name
			1061: // duplicate key name
			// 1062 (duplicate entry) is intentionally NOT benign: 042_skill_bodies_to_files
			// uses a deliberate duplicate-key INSERT to block when preflight fails.
			return true
		default:
			return false
		}
	}
	// Fallback for drivers that wrap without *mysql.MySQLError: only match the
	// same 1050/1060/1061 semantics — never a bare "already exists".
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") ||
		strings.Contains(msg, "duplicate key name") ||
		(strings.Contains(msg, "table") && strings.Contains(msg, "already exists"))
}
