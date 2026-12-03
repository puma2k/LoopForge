package repo

import (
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
// MySQL GET_LOCK so concurrent replicas do not race, and baselines migrations
// that are already effectively present so a fully-migrated DB never fails boot.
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
	locked, err := acquireSQLMigrationLock(sqlDB)
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("sql migrate: timed out waiting for GET_LOCK(" + sqlMigrationLockName + ")")
	}
	defer releaseSQLMigrationLock(sqlDB)

	applied, err := loadAppliedSQLMigrations(sqlDB)
	if err != nil {
		return err
	}

	pending := 0
	for _, file := range files {
		if _, ok := applied[file.Version]; ok {
			continue
		}
		action, err := resolveSQLMigrationAction(sqlDB, file)
		if err != nil {
			return err
		}
		switch action {
		case sqlMigrationBaseline:
			if err := recordSQLMigration(sqlDB, file, time.Now().UTC()); err != nil {
				return err
			}
			log.Printf("sql migrate: baselined %s (already present)", file.Version)
			applied[file.Version] = file.Checksum
			pending++
		case sqlMigrationApply:
			if err := execSQLMigration(sqlDB, file.SQL); err != nil {
				if isBenignAlreadyAppliedSQLError(err) {
					if recErr := recordSQLMigration(sqlDB, file, time.Now().UTC()); recErr != nil {
						return recErr
					}
					log.Printf("sql migrate: baselined %s (already present)", file.Version)
					applied[file.Version] = file.Checksum
					pending++
					continue
				}
				return fmt.Errorf("sql migrate apply %s: %w", file.Version, err)
			}
			if err := recordSQLMigration(sqlDB, file, time.Now().UTC()); err != nil {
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

func resolveSQLMigrationAction(db *sql.DB, file sqlMigrationFile) (sqlMigrationAction, error) {
	if obsoleteSQLMigration(file.Version) {
		return sqlMigrationBaseline, nil
	}
	present, err := sqlMigrationEffectivelyApplied(db, file.Version)
	if err != nil {
		return 0, err
	}
	if present {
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

func acquireSQLMigrationLock(db *sql.DB) (bool, error) {
	var got sql.NullInt64
	if err := db.QueryRow("SELECT GET_LOCK(?, ?)", sqlMigrationLockName, sqlMigrationLockWait).Scan(&got); err != nil {
		return false, fmt.Errorf("GET_LOCK: %w", err)
	}
	return got.Valid && got.Int64 == 1, nil
}

func releaseSQLMigrationLock(db *sql.DB) {
	var ignored sql.NullInt64
	_ = db.QueryRow("SELECT RELEASE_LOCK(?)", sqlMigrationLockName).Scan(&ignored)
}

func loadAppliedSQLMigrations(db *sql.DB) (map[string]string, error) {
	rows, err := db.Query(`SELECT version, checksum FROM schema_migrations`)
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

func recordSQLMigration(db *sql.DB, file sqlMigrationFile, at time.Time) error {
	_, err := db.Exec(
		`INSERT INTO schema_migrations (version, applied_at, checksum) VALUES (?, ?, ?)`,
		file.Version, at.UTC(), file.Checksum,
	)
	if err != nil {
		return fmt.Errorf("record schema_migrations %s: %w", file.Version, err)
	}
	return nil
}

func execSQLMigration(db *sql.DB, body string) error {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil
	}
	_, err := db.Exec(body)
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

func sqlMigrationEffectivelyApplied(db *sql.DB, version string) (bool, error) {
	switch {
	case strings.HasPrefix(version, "001_"):
		adapter, err := columnExists(db, "run_telemetry", "adapter")
		if err != nil {
			return false, err
		}
		level, err := columnExists(db, "run_logs", "level")
		if err != nil {
			return false, err
		}
		return adapter && level, nil
	case version == "042_run_artifacts_content_mediumtext.sql":
		ok, err := columnDataType(db, "run_artifacts", "content", "mediumtext")
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
		// Table missing ⇒ GORM has not created it yet; let the script no-op via
		// its information_schema guard, or skip when the table is absent.
		exists, err := tableExists(db, "run_artifacts")
		if err != nil {
			return false, err
		}
		return !exists, nil
	default:
		return false, nil
	}
}

func columnExists(db *sql.DB, table, column string) (bool, error) {
	var n int
	err := db.QueryRow(`
SELECT COUNT(*) FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, table, column).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("inspect %s.%s: %w", table, column, err)
	}
	return n > 0, nil
}

func columnDataType(db *sql.DB, table, column, want string) (bool, error) {
	var dataType sql.NullString
	err := db.QueryRow(`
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

func tableExists(db *sql.DB, table string) (bool, error) {
	var n int
	err := db.QueryRow(`
SELECT COUNT(*) FROM information_schema.tables
WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' AND table_name = ?`, table).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	return n > 0, nil
}

func isBenignAlreadyAppliedSQLError(err error) bool {
	var me *mysql.MySQLError
	if !errors.As(err, &me) {
		msg := strings.ToLower(err.Error())
		return strings.Contains(msg, "duplicate column") ||
			strings.Contains(msg, "duplicate key name") ||
			strings.Contains(msg, "already exists")
	}
	switch me.Number {
	case 1050, // table already exists
		1060, // duplicate column name
		1061, // duplicate key name
		1062: // duplicate entry (idempotent inserts)
		return true
	default:
		return false
	}
}
