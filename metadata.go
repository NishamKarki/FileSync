////// Author: Santosh Tripathee
//
// The metadata database stores file identities, version history, chunk information, and
// synchronization state. Schema setup makes these records available to local processing and
// network transfers.

package main

import (
	"database/sql"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// InitializeMetadataDatabase launches the SQLite metadata store alongside Synced Files, configures WAL mode,
// and applies the schema changes needed by this build.
//
// FileSync retains one metadata database for file versions, chunk identities, conflicts, archive
// history, synchronization state, and device information. Initialization is designed to work for
// both a new installation and an older database that needs newer columns added.
func InitializeMetadataDatabase(syncFolderPath string) (*sql.DB, error) {
	// Record filesync.db beside Synced Files rather than inside it so FileSync's own metadata is
	// not detected and processed as a synchronized user file.
	metadataDatabaseFile := filepath.Join(filepath.Dir(syncFolderPath), "filesync.db")

	// Open SQLite with an initial busy timeout so short database locks do not
	// immediately fail concurrent metadata operations.
	outboundNetworkConnection, inputOpenError := sql.Open("sqlite", metadataDatabaseFile+"?_pragma=busy_timeout(5000)")
	if inputOpenError != nil {
		return nil, inputOpenError
	}

	// FileSync serializes access through one SQLite connection. This avoids
	// unnecessary competing writers and keeps behavior predictable with the
	// application's existing database operations.
	outboundNetworkConnection.SetMaxOpenConns(1)
	outboundNetworkConnection.SetMaxIdleConns(1)

	// Extend the busy timeout and enable WAL journaling.
	// WAL allows reads to coexist more smoothly with writes and is useful when
	// watcher, sync, archive, and UI operations access metadata close together.
	for _, schemaInspectionQuery := range []string{"PRAGMA busy_timeout = 10000", "PRAGMA journal_mode = WAL"} {
		if _, pathResolutionError := outboundNetworkConnection.Exec(schemaInspectionQuery); pathResolutionError != nil {
			outboundNetworkConnection.Close()
			return nil, pathResolutionError
		}
	}

	// Ping forces the connection to be established now so startup detects an
	// unusable database before later metadata operations begin.
	if currentOperationError := outboundNetworkConnection.Ping(); currentOperationError != nil {
		return nil, currentOperationError
	}

	// Set up the core tables using idempotent CREATE TABLE IF NOT EXISTS statements, preserving
	// data from an existing installation.
	if currentOperationError := createMetadataDatabaseTables(outboundNetworkConnection); currentOperationError != nil {
		return nil, currentOperationError
	}

	// Santosh Tripathee: tables for archived files and their history
	// Archive metadata is initialized separately because its schema and event
	// history are maintained by the archive subsystem.
	if currentOperationError := createArchiveTables(outboundNetworkConnection); currentOperationError != nil {
		outboundNetworkConnection.Close()
		return nil, currentOperationError
	}

	// Santosh Tripathee's conflict metadata migrations, integrated with the registry.
	// Installations created before these columns were added already have the tables, so the columns
	// are checked individually rather than assuming every database is current.
	metadataSchemaMigrations := [][2]string{
		{"file_versions", "content_hash"},
		{"files", "last_synced_hash"},
		{"files", "archived_at"},
	}

	// Include each TEXT migration only when pragma_table_info confirms that the column does not
	// already exist. This keeps startup safe to run repeatedly.
	for _, currentColumnIndex := range metadataSchemaMigrations {
		if currentOperationError := addColumnIfMissing(outboundNetworkConnection, currentColumnIndex[0], currentColumnIndex[1], "TEXT"); currentOperationError != nil {
			outboundNetworkConnection.Close()
			return nil, currentOperationError
		}
	}

	// Maintain the chunk size used by the most recent successful synchronization. It is stored as
	// INTEGER because the value represents a byte count.
	if currentOperationError := addColumnIfMissing(outboundNetworkConnection, "files", "last_sync_chunk_size", "INTEGER"); currentOperationError != nil {
		outboundNetworkConnection.Close()
		return nil, currentOperationError
	}

	// At this point the schema is ready for the rest of the application.
	return outboundNetworkConnection, nil
}

// createMetadataDatabaseTables ensures core metadata, conflict, and device registry tables are present.
//
// CREATE TABLE IF NOT EXISTS makes this safe during every startup. Existing
// tables retain their rows, while a new database receives the complete base
// schema before later migrations are checked.
func createMetadataDatabaseTables(metadataDatabaseHandle *sql.DB) error {
	// Keep the DDL statements together so each required subsystem can be
	// initialized through the same execution loop.
	schemaDDLStatements := []string{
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

		// Log the expected SHA-256 digest and numeric position of each chunk belonging to a
		// particular file version.
		`CREATE TABLE IF NOT EXISTS chunks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			file_version_id INTEGER NOT NULL,
			chunk_index INTEGER NOT NULL,
			chunk_hash TEXT NOT NULL,
			FOREIGN KEY (file_version_id) REFERENCES file_versions(id)
		);`,

		// Author: Santosh Tripathee
		// PreserveConflictingRevisions rows preserve the three-way hash state and the location of the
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

		// Record coordinator/device information used to identify registered peers and determine
		// where they can be reached on the network.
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
	for _, schemaMigrationStatement := range schemaDDLStatements {
		if currentOperationError := executeTableCreation(metadataDatabaseHandle, schemaMigrationStatement); currentOperationError != nil {
			return currentOperationError
		}
	}

	return nil
}

// executeTableCreation runs a table creation statement that can be repeated at startup.
//
// Keeping the execution in a helper gives createMetadataDatabaseTables one consistent place to
// propagate schema creation errors.
func executeTableCreation(metadataDatabaseHandle *sql.DB, databaseQueryText string) error {
	_, statementExecutionError := metadataDatabaseHandle.Exec(databaseQueryText)
	return statementExecutionError
}

// Author: Santosh Tripathee. Integration: Rabindra Neupane.
// Rabindra Neupane
// addColumnIfMissing checks SQLite's schema before adding a column for older installations.
//
// This supplies a lightweight migration mechanism for FileSync installations created with an older
// schema. Existing databases gain new fields without dropping tables or losing stored
// file/version/conflict metadata.
func addColumnIfMissing(metadataDatabaseHandle *sql.DB, databaseTableName string, currentColumnValue string, databaseColumnType string) error {
	// Ask SQLite's schema metadata whether the requested column is already present. COUNT allows
	// the migration to remain idempotent across repeated startups.
	var doesDigestMatch int
	currentOperationError := metadataDatabaseHandle.QueryRow(
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		databaseTableName, currentColumnValue,
	).Scan(&doesDigestMatch)
	if currentOperationError != nil {
		return currentOperationError
	}

	// Nothing needs to change when the schema already contains this column.
	if doesDigestMatch > 0 {
		return nil
	}

	// ALTER TABLE is executed only after confirming the column is absent.
	// The table, column, and type values come from FileSync's internal migration
	// definitions rather than arbitrary frontend input.
	_, currentOperationError = metadataDatabaseHandle.Exec("ALTER TABLE " + databaseTableName + " ADD COLUMN " + currentColumnValue + " " + databaseColumnType)
	return currentOperationError
}
