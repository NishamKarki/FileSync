// Author: Santosh Tripathee
//
// SQLite metadata database initialization, WAL configuration, base schema
// creation, and idempotent column migrations alongside Synced Files.

package main

import (
	"database/sql"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// InitDatabase opens filesync.db beside syncRootFolder, configures single-writer
// WAL mode, creates core and archive tables, and applies incremental migrations.
func InitDatabase(syncRootFolder string) (*sql.DB, error) {
	// Place filesync.db outside Synced Files so database writes never trigger syncs.
	sqliteDbPath := filepath.Join(filepath.Dir(syncRootFolder), "filesync.db")
	sqliteDbConn, dbOpenErr := sql.Open("sqlite", sqliteDbPath+"?_pragma=busy_timeout(5000)")
	if dbOpenErr != nil {
		return nil, dbOpenErr
	}

	// Serialize SQLite access through a single pooled connection.
	sqliteDbConn.SetMaxOpenConns(1)
	sqliteDbConn.SetMaxIdleConns(1)

	// Enable WAL journaling and extend the busy timeout for concurrent readers.
	for _, pragmaSqlStmt := range []string{"PRAGMA busy_timeout = 10000", "PRAGMA journal_mode = WAL"} {
		if _, pragmaExecErr := sqliteDbConn.Exec(pragmaSqlStmt); pragmaExecErr != nil {
			sqliteDbConn.Close()
			return nil, pragmaExecErr
		}
	}

	// Verify connectivity and initialize core metadata plus archive schemas.
	if dbPingErr := sqliteDbConn.Ping(); dbPingErr != nil {
		return nil, dbPingErr
	}
	if baseSchemaErr := createMetadataTables(sqliteDbConn); baseSchemaErr != nil {
		return nil, baseSchemaErr
	}
	// Author: Santosh Tripathee (archive metadata schema)
	if archiveSchemaErr := createArchiveTables(sqliteDbConn); archiveSchemaErr != nil {
		sqliteDbConn.Close()
		return nil, archiveSchemaErr
	}

	// Apply additive TEXT column migrations for older SQLite databases.
	// Author: Santosh Tripathee
	pendingTextCols := [][2]string{
		{"file_versions", "content_hash"},
		{"files", "last_synced_hash"},
		{"files", "archived_at"},
	}
	for _, colPairSpec := range pendingTextCols {
		if colMigrateErr := ensureMetadataColumn(sqliteDbConn, colPairSpec[0], colPairSpec[1], "TEXT"); colMigrateErr != nil {
			sqliteDbConn.Close()
			return nil, colMigrateErr
		}
	}

	// Ensure the integer column tracking the last synced chunk byte size exists.
	if intColErr := ensureMetadataColumn(sqliteDbConn, "files", "last_sync_chunk_size", "INTEGER"); intColErr != nil {
		sqliteDbConn.Close()
		return nil, intColErr
	}
	return sqliteDbConn, nil
}

// executeTableCreation runs a single idempotent DDL statement on sqliteDbConn.
func executeTableCreation(sqliteDbConn *sql.DB, ddlStatementSql string) error {
	_, ddlExecErr := sqliteDbConn.Exec(ddlStatementSql)
	return ddlExecErr
}

// createMetadataTables executes idempotent CREATE TABLE statements for files,
// file_versions, chunks, conflicts, and device_registry.
func createMetadataTables(sqliteDbConn *sql.DB) error {
	coreTableDdls := []string{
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

	// Create each core table sequentially, stopping on the first DDL failure.
	for _, tableDdlSql := range coreTableDdls {
		if tableInitErr := executeTableCreation(sqliteDbConn, tableDdlSql); tableInitErr != nil {
			return tableInitErr
		}
	}
	return nil
}

// ensureMetadataColumn inspects pragma_table_info and runs ALTER TABLE ADD
// COLUMN only when targetColumnName is absent from targetTableName.
// Author: Santosh Tripathee / Rabindra Neupane
func ensureMetadataColumn(sqliteDbConn *sql.DB, targetTableName string, targetColumnName string, columnSqlType string) error {
	var matchingColCount int
	pragmaScanErr := sqliteDbConn.QueryRow(
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		targetTableName, targetColumnName,
	).Scan(&matchingColCount)
	if pragmaScanErr != nil {
		return pragmaScanErr
	}
	if matchingColCount > 0 {
		return nil
	}

	// Alter the table using internal schema constants when the column is missing.
	_, alterExecErr := sqliteDbConn.Exec("ALTER TABLE " + targetTableName + " ADD COLUMN " + targetColumnName + " " + columnSqlType)
	return alterExecErr
}
