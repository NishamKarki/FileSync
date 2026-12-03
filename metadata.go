////// Aurthor: Santosh Tripathee

package main

import (
	"database/sql"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// InitDatabase opens the SQLite metadata store alongside Synced Files, configures WAL mode,
// and ensures all required tables and migration columns exist.
func InitDatabase(syncFolderPath string) (*sql.DB, error) {
	dbFile := filepath.Join(filepath.Dir(syncFolderPath), "filesync.db")
	conn, err := sql.Open("sqlite", dbFile+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)

	for _, pragma := range []string{"PRAGMA busy_timeout = 10000", "PRAGMA journal_mode = WAL"} {
		if _, pErr := conn.Exec(pragma); pErr != nil {
			conn.Close()
			return nil, pErr
		}
	}

	if err := conn.Ping(); err != nil {
		return nil, err
	}
	if err := createTables(conn); err != nil {
		return nil, err
	}
	// Santosh Tripathee: tables for archived files and their history
	if err := createArchiveTables(conn); err != nil {
		conn.Close()
		return nil, err
	}

	// Santosh Tripathee's conflict metadata migrations, integrated with the registry.
	migrations := [][2]string{
		{"file_versions", "content_hash"},
		{"files", "last_synced_hash"},
		{"files", "archived_at"},
	}
	for _, col := range migrations {
		if err := addColumnIfMissing(conn, col[0], col[1], "TEXT"); err != nil {
			conn.Close()
			return nil, err
		}
	}
	if err := addColumnIfMissing(conn, "files", "last_sync_chunk_size", "INTEGER"); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// createTables ensures core metadata, conflict, and device registry tables are present.
func createTables(db *sql.DB) error {
	ddlStatements := []string{
		`CREATE TABLE IF NOT EXISTS files (
			id TEXT PRIMARY KEY,
			path TEXT NOT NULL,
			name TEXT NOT NULL,
			current_version INTEGER NOT NULL DEFAULT 1,
			size INTEGER,
			modified_by TEXT,
			last_synced_hash TEXT,
			last_sync_chunk_size INTEGER,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);`,
		`CREATE TABLE IF NOT EXISTS file_versions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			file_id TEXT NOT NULL,
			version_number INTEGER NOT NULL,
			based_on_version INTEGER,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			device_id TEXT,
			content_hash TEXT,
			FOREIGN KEY (file_id) REFERENCES files(id)
		);`,
		`CREATE TABLE IF NOT EXISTS chunks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			file_version_id INTEGER NOT NULL,
			chunk_index INTEGER NOT NULL,
			chunk_hash TEXT NOT NULL,
			FOREIGN KEY (file_version_id) REFERENCES file_versions(id)
		);`,
		// Author: Santosh Tripathee
		`CREATE TABLE IF NOT EXISTS conflicts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			file_id TEXT NOT NULL,
			local_hash TEXT NOT NULL,
			incoming_hash TEXT NOT NULL,
			base_hash TEXT,
			sender_device_id TEXT,
			conflict_copy TEXT NOT NULL,
			detected_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			status TEXT NOT NULL DEFAULT 'open',
			resolution TEXT,
			resolved_at DATETIME
		);`,
		`CREATE TABLE IF NOT EXISTS device_registry (
			registration_key TEXT NOT NULL UNIQUE,
			device_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			ip TEXT NOT NULL,
			port INTEGER NOT NULL,
			last_seen INTEGER NOT NULL
		);`,
	}

	for _, stmt := range ddlStatements {
		if err := executeTableCreation(db, stmt); err != nil {
			return err
		}
	}
	return nil
}

// executeTableCreation runs an idempotent DDL statement against the SQLite handle.
func executeTableCreation(db *sql.DB, query string) error {
	_, err := db.Exec(query)
	return err
}

// Author: Santosh Tripathee. Integration: Rabindra Neupane.
// Rabindra Neupane
// addColumnIfMissing appends a column to an existing SQLite table when absent.
func addColumnIfMissing(db *sql.DB, table string, column string, columnType string) error {
	var matches int
	err := db.QueryRow(
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		table, column,
	).Scan(&matches)
	if err != nil {
		return err
	}
	if matches > 0 {
		return nil
	}

	_, err = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + columnType)
	return err
}
