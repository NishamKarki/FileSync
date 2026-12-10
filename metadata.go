////// Author: Santosh Tripathee
//
// SQLite metadata initialization and schema management for FileSync.
//
// This file creates the local filesync.db database beside the managed workspace,
// configures SQLite for FileSync's access pattern, creates the core metadata
// tables, and applies lightweight migrations required by newer application
// features without recreating an existing user's database.

package main

import (
	"database/sql"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// InitDatabase opens the SQLite metadata store alongside Synced Files, configures WAL mode,
// and ensures all required tables and migration columns exist.
//
// FileSync keeps one metadata database for file versions, chunk identities,
// conflicts, archive history, synchronization state, and device information.
// Initialization is designed to work for both a new installation and an older
// database that needs newer columns added.
func InitDatabase(syncFolderPath string) (*sql.DB, error) {
	// Store filesync.db beside Synced Files rather than inside it so FileSync's
	// own metadata is not detected and processed as a synchronized user file.
	dbFile := filepath.Join(filepath.Dir(syncFolderPath), "filesync.db")

	// Open SQLite with an initial busy timeout so short database locks do not
	// immediately fail concurrent metadata operations.
	conn, err := sql.Open("sqlite", dbFile+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}

	// FileSync serializes access through one SQLite connection. This avoids
	// unnecessary competing writers and keeps behavior predictable with the
	// application's existing database operations.
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)

	// Extend the busy timeout and enable WAL journaling.
	// WAL allows reads to coexist more smoothly with writes and is useful when
	// watcher, sync, archive, and UI operations access metadata close together.
	for _, pragma := range []string{"PRAGMA busy_timeout = 10000", "PRAGMA journal_mode = WAL"} {
		if _, pErr := conn.Exec(pragma); pErr != nil {
			conn.Close()
			return nil, pErr
		}
	}

	// Ping forces the connection to be established now so startup detects an
	// unusable database before later metadata operations begin.
	if err := conn.Ping(); err != nil {
		return nil, err
	}

	// Create the core tables using idempotent CREATE TABLE IF NOT EXISTS
	// statements, preserving data from an existing installation.
	if err := createTables(conn); err != nil {
		return nil, err
	}

	// Santosh Tripathee: tables for archived files and their history
	// Archive metadata is initialized separately because its schema and event
	// history are maintained by the archive subsystem.
	if err := createArchiveTables(conn); err != nil {
		conn.Close()
		return nil, err
	}

	// Santosh Tripathee's conflict metadata migrations, integrated with the registry.
	// These columns were introduced after the original tables existed, so they
	// are checked individually rather than assuming every database is current.
	migrations := [][2]string{
		{"file_versions", "content_hash"},
		{"files", "last_synced_hash"},
		{"files", "archived_at"},
	}

	// Add each TEXT migration only when pragma_table_info confirms that the
	// column does not already exist. This keeps startup safe to run repeatedly.
	for _, col := range migrations {
		if err := addColumnIfMissing(conn, col[0], col[1], "TEXT"); err != nil {
			conn.Close()
			return nil, err
		}
	}

	// Track the chunk size used by the most recent successful synchronization.
	// It is stored as INTEGER because the value represents a byte count.
	if err := addColumnIfMissing(conn, "files", "last_sync_chunk_size", "INTEGER"); err != nil {
		conn.Close()
		return nil, err
	}

	// At this point the schema is ready for the rest of the application.
	return conn, nil
}

// createTables ensures core metadata, conflict, and device registry tables are present.
//
// CREATE TABLE IF NOT EXISTS makes this safe during every startup. Existing
// tables retain their rows, while a new database receives the complete base
// schema before later migrations are checked.
func createTables(db *sql.DB) error {
	// Keep the DDL statements together so each required subsystem can be
	// initialized through the same execution loop.
	ddlStatements := []string{
		// One row per managed file. current_version points to the active logical
		// version while synchronization fields track the last shared state.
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

		// Preserve version history separately from the current files row.
		// content_hash stores the SHA-256 digest of the complete file version.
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

		// Store the expected SHA-256 digest and numeric position of every chunk
		// belonging to a particular file version.
		`CREATE TABLE IF NOT EXISTS chunks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			file_version_id INTEGER NOT NULL,
			chunk_index INTEGER NOT NULL,
			chunk_hash TEXT NOT NULL,
			FOREIGN KEY (file_version_id) REFERENCES file_versions(id)
		);`,

		// Author: Santosh Tripathee
		// Conflict rows preserve the three-way hash state and the location of the
		// incoming copy until the user chooses a resolution.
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

		// Store coordinator/device information used to identify registered peers
		// and determine where they can be reached on the network.
		`CREATE TABLE IF NOT EXISTS device_registry (
			registration_key TEXT NOT NULL UNIQUE,
			device_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			ip TEXT NOT NULL,
			port INTEGER NOT NULL,
			last_seen INTEGER NOT NULL
		);`,
	}

	// Execute each table definition independently and stop immediately if the
	// database rejects any part of the required base schema.
	for _, stmt := range ddlStatements {
		if err := executeTableCreation(db, stmt); err != nil {
			return err
		}
	}

	return nil
}

// executeTableCreation runs an idempotent DDL statement against the SQLite handle.
//
// Keeping the execution in a helper gives createTables one consistent place to
// propagate schema creation errors.
func executeTableCreation(db *sql.DB, query string) error {
	_, err := db.Exec(query)
	return err
}

// Author: Santosh Tripathee. Integration: Rabindra Neupane.
// Rabindra Neupane
// addColumnIfMissing appends a column to an existing SQLite table when absent.
//
// This provides a lightweight migration mechanism for FileSync installations
// created with an older schema. Existing databases gain new fields without
// dropping tables or losing stored file/version/conflict metadata.
func addColumnIfMissing(db *sql.DB, table string, column string, columnType string) error {
	// Ask SQLite's schema metadata whether the requested column already exists.
	// COUNT allows the migration to remain idempotent across repeated startups.
	var matches int
	err := db.QueryRow(
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		table, column,
	).Scan(&matches)
	if err != nil {
		return err
	}

	// Nothing needs to change when the schema already contains this column.
	if matches > 0 {
		return nil
	}

	// ALTER TABLE is executed only after confirming the column is absent.
	// The table, column, and type values come from FileSync's internal migration
	// definitions rather than arbitrary frontend input.
	_, err = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + columnType)
	return err
}
