package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS buildpacks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    org_name TEXT NOT NULL,
    space_name TEXT NOT NULL,
    app_name TEXT NOT NULL,
    date_created TEXT NOT NULL,
    date_last_updated TEXT NOT NULL,
    buildpack_name TEXT NOT NULL,
    buildpack_version TEXT NOT NULL,
    stack_droplet TEXT NOT NULL,
    stack_app TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_buildpacks_app
    ON buildpacks (org_name, space_name, app_name);

CREATE INDEX IF NOT EXISTS idx_buildpacks_buildpack
    ON buildpacks (buildpack_name, buildpack_version, stack_app, stack_droplet);
`

const insertSQL = `
INSERT INTO buildpacks (
    org_name,
    space_name,
    app_name,
    date_created,
    date_last_updated,
    buildpack_name,
    buildpack_version,
    stack_droplet,
	stack_app
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
`

// Store manages the SQLite database used by buildpackusage.
type Store struct {
	db *sql.DB
}

// DropletBuildpack represents a single droplet/buildpack record.
type DropletBuildpack struct {
	OrgName          string
	SpaceName        string
	AppName          string
	DateCreated      time.Time
	DateLastUpdated  time.Time
	BuildpackName    string
	BuildpackVersion string
	StackDroplet     string
	StackApp         string
}

// Open opens the SQLite database at the given path and ensures the schema exists.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}

	database, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}

	database.SetMaxOpenConns(1)

	if _, err := database.ExecContext(context.Background(), "PRAGMA busy_timeout = 5000"); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("configure sqlite busy timeout: %w", err)
	}
	if _, err := database.ExecContext(context.Background(), "PRAGMA foreign_keys = ON"); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("enable sqlite foreign keys: %w", err)
	}
	if _, err := database.ExecContext(context.Background(), schemaSQL); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("initialize sqlite schema: %w", err)
	}

	return &Store{db: database}, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Insert stores a single droplet/buildpack record.
func (s *Store) Insert(ctx context.Context, record DropletBuildpack) error {
	return s.InsertMany(ctx, []DropletBuildpack{record})
}

// InsertMany stores multiple droplet/buildpack records in a single transaction.
func (s *Store) InsertMany(ctx context.Context, records []DropletBuildpack) error {
	if s == nil || s.db == nil {
		return errors.New("database is not initialized")
	}
	if len(records) == 0 {
		return nil
	}

	for i, record := range records {
		if err := record.Validate(); err != nil {
			return fmt.Errorf("record %d: %w", i, err)
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return fmt.Errorf("prepare insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for _, record := range records {
		if _, err := stmt.ExecContext(
			ctx,
			record.OrgName,
			record.SpaceName,
			record.AppName,
			record.DateCreated.UTC().Format(time.RFC3339Nano),
			record.DateLastUpdated.UTC().Format(time.RFC3339Nano),
			record.BuildpackName,
			record.BuildpackVersion,
			record.StackDroplet,
			record.StackApp,
		); err != nil {
			return fmt.Errorf("insert droplet buildpack: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

// List returns all stored droplet/buildpack records in a stable order.
func (s *Store) List(ctx context.Context) ([]DropletBuildpack, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("database is not initialized")
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT org_name, space_name, app_name, date_created, date_last_updated, buildpack_name, buildpack_version, stack_droplet, stack_app
FROM buildpacks
ORDER BY org_name, space_name, app_name, buildpack_name, buildpack_version, stack_droplet, stack_app, date_created, date_last_updated
`)
	if err != nil {
		return nil, fmt.Errorf("query droplet buildpacks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var records []DropletBuildpack
	for rows.Next() {
		var record DropletBuildpack
		var createdAt string
		var updatedAt string
		if err := rows.Scan(
			&record.OrgName,
			&record.SpaceName,
			&record.AppName,
			&createdAt,
			&updatedAt,
			&record.BuildpackName,
			&record.BuildpackVersion,
			&record.StackDroplet,
			&record.StackApp,
		); err != nil {
			return nil, fmt.Errorf("scan droplet buildpack: %w", err)
		}

		if record.DateCreated, err = parseTime(createdAt); err != nil {
			return nil, fmt.Errorf("parse date_created for %s/%s/%s: %w", record.OrgName, record.SpaceName, record.AppName, err)
		}
		if record.DateLastUpdated, err = parseTime(updatedAt); err != nil {
			return nil, fmt.Errorf("parse date_last_updated for %s/%s/%s: %w", record.OrgName, record.SpaceName, record.AppName, err)
		}

		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate droplet buildpacks: %w", err)
	}

	return records, nil
}

// Count returns the number of stored rows.
func (s *Store) Count(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("database is not initialized")
	}

	var count int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM buildpacks`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count droplet buildpacks: %w", err)
	}
	return count, nil
}

// Validate ensures the record contains all required values.
func (r DropletBuildpack) Validate() error {
	if strings.TrimSpace(r.OrgName) == "" {
		return errors.New("org name is required")
	}
	if strings.TrimSpace(r.SpaceName) == "" {
		return errors.New("space name is required")
	}
	if strings.TrimSpace(r.AppName) == "" {
		return errors.New("app name is required")
	}
	if r.DateCreated.IsZero() {
		return errors.New("date created is required")
	}
	if r.DateLastUpdated.IsZero() {
		return errors.New("date last updated is required")
	}
	if strings.TrimSpace(r.BuildpackName) == "" {
		return errors.New("buildpack name is required")
	}
	if strings.TrimSpace(r.BuildpackVersion) == "" {
		return errors.New("buildpack version is required")
	}
	if strings.TrimSpace(r.StackApp) == "" {
		return errors.New("stack app is required")
	}
	if strings.TrimSpace(r.StackDroplet) == "" {
		return errors.New("stack droplet is required")
	}
	return nil
}

func parseTime(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, errors.New("empty time value")
	}

	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed, nil
	}
	return time.Parse(time.RFC3339, value)
}
