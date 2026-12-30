// Package store implements SQLite persistence for dedup history and cached card metadata.
package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

var (
	migrateCfgOnce sync.Once
	migrateErr     error
)

func runMigrations(ctx context.Context, db *sql.DB) error {
	migrateCfgOnce.Do(func() {
		sub, err := fs.Sub(migrationFS, "migrations")
		if err != nil {
			migrateErr = err
			return
		}
		goose.SetBaseFS(sub)
		// Keep CLI --json output free of routine migration log chatter; migration errors are still returned.
		goose.SetLogger(goose.NopLogger())
		migrateErr = goose.SetDialect("sqlite")
	})
	if migrateErr != nil {
		return migrateErr
	}
	return goose.UpContext(ctx, db, ".")
}

// DedupKind labels how a candidate matched dedup.
type DedupKind string

const (
	DedupNew      DedupKind = "new"
	DedupUploaded DedupKind = "uploaded"
	DedupOnDisk   DedupKind = "on_disk"
)

// DedupMatch describes a single candidate's match outcome.
type DedupMatch struct {
	Kind DedupKind
}

// DedupSnapshot is an in-memory snapshot of dedup state for one camera.
type DedupSnapshot struct {
	uploadedKeys map[string]bool
	diskKeys     map[string]bool
}

// Lookup returns dedup outcome for a camera item. Disk items match on exact filename and byte size.
func (s *DedupSnapshot) Lookup(filename string, size uint64, captureUnix int64) DedupMatch {
	dedupKey := MakeDedupKey(captureUnix, size, filename)
	if s.uploadedKeys[dedupKey] {
		return DedupMatch{Kind: DedupUploaded}
	}
	if s.diskKeys[filename+"\x00"+strconv.FormatUint(size, 10)] {
		return DedupMatch{Kind: DedupOnDisk}
	}
	return DedupMatch{Kind: DedupNew}
}

// MakeDedupKey builds the canonical transfer dedup key.
func MakeDedupKey(captureUnix int64, size uint64, filename string) string {
	return fmt.Sprintf("%d:%d:%s", captureUnix, size, filename)
}

// TransferRecord is one row in transfers.
type TransferRecord struct {
	DirRoot      string
	CameraSerial string
	DedupKey     string
	CameraName   string
	Filename     string
	ByteSize     uint64
	CaptureUnix  int64
	SHA256       string
	LocalPath    string
	UploadedAt   time.Time
}

// DirEntry is one file currently present in a destination directory.
type DirEntry struct {
	RelPath  string
	Filename string
	ByteSize uint64
}

// CameraState is the persisted status row for one camera.
type CameraState struct {
	CameraName    string
	CameraSerial  string
	Model         string
	LastSeenAt    time.Time
	HasLastSeen   bool
	LastBatchJSON string
}

// Store wraps SQLite with WAL and serialized connections.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the SQLite database at dbPath and applies migrations.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o775); err != nil {
		return nil, fmt.Errorf("creating state directory: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(dbPath) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening sqlite database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pinging sqlite database: %w", err)
	}
	if err := runMigrations(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("running sqlite migrations: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// LoadDedupSnapshot loads transfers and dir_files for a camera into memory for fast planning.
func (s *Store) LoadDedupSnapshot(ctx context.Context, cameraName string) (*DedupSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snap := &DedupSnapshot{
		uploadedKeys: map[string]bool{},
		diskKeys:     map[string]bool{},
	}
	rows, err := s.db.QueryContext(ctx, `SELECT dedup_key FROM transfers WHERE camera_name = ?`, cameraName)
	if err != nil {
		return nil, fmt.Errorf("querying transfers for snapshot: %w", err)
	}
	for rows.Next() {
		var dk string
		if err := rows.Scan(&dk); err != nil {
			_ = rows.Close()
			return nil, err
		}
		snap.uploadedKeys[dk] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	drows, err := s.db.QueryContext(ctx, `SELECT filename, byte_size FROM dir_files WHERE camera_name = ?`, cameraName)
	if err != nil {
		return nil, fmt.Errorf("querying dir_files for snapshot: %w", err)
	}
	defer func() { _ = drows.Close() }()
	for drows.Next() {
		var fn string
		var bs int64
		if err := drows.Scan(&fn, &bs); err != nil {
			return nil, err
		}
		snap.diskKeys[fn+"\x00"+strconv.FormatInt(bs, 10)] = true
	}
	return snap, drows.Err()
}

// RecordTransfer inserts a transfer history row and mirrors it into dir_files atomically.
func (s *Store) RecordTransfer(ctx context.Context, t TransferRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if t.DedupKey == "" {
		t.DedupKey = MakeDedupKey(t.CaptureUnix, t.ByteSize, t.Filename)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transfer tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO transfers
		(camera_serial, dedup_key, camera_name, filename, byte_size, capture_unix, sha256, local_path, uploaded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.CameraSerial, t.DedupKey, t.CameraName, t.Filename, int64(t.ByteSize), t.CaptureUnix, t.SHA256, t.LocalPath, t.UploadedAt.Unix()); err != nil {
		return fmt.Errorf("inserting transfer row: %w", err)
	}
	rel, err := filepath.Rel(t.DirRoot, t.LocalPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = filepath.Base(t.LocalPath)
	}
	diskName := filepath.Base(t.LocalPath)
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO dir_files (camera_name, rel_path, filename, byte_size)
		VALUES (?, ?, ?, ?)`, t.CameraName, filepath.ToSlash(rel), diskName, int64(t.ByteSize)); err != nil {
		return fmt.Errorf("updating dir_files on transfer: %w", err)
	}
	return tx.Commit()
}

// ReplaceDirFiles atomically replaces the dir_files mirror rows for one camera.
func (s *Store) ReplaceDirFiles(ctx context.Context, cameraName string, entries []DirEntry) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning dir scan tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM dir_files WHERE camera_name = ?`, cameraName); err != nil {
		return fmt.Errorf("clearing old dir_files: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO dir_files (camera_name, rel_path, filename, byte_size) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing dir_files insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, e := range entries {
		if _, err := stmt.ExecContext(ctx, cameraName, e.RelPath, e.Filename, int64(e.ByteSize)); err != nil {
			return fmt.Errorf("inserting dir_files row: %w", err)
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	return tx.Commit()
}

// TouchCameraState upserts one camera's persisted state row.
func (s *Store) TouchCameraState(ctx context.Context, st CameraState) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var lastSeen any
	if st.HasLastSeen && !st.LastSeenAt.IsZero() {
		lastSeen = st.LastSeenAt.Unix()
	}
	batch := st.LastBatchJSON
	if batch == "" {
		batch = "{}"
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO camera_state (camera_name, camera_serial, model, last_seen_at, last_batch_json, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(camera_name) DO UPDATE SET
			camera_serial = COALESCE(NULLIF(excluded.camera_serial, ''), camera_state.camera_serial),
			model = COALESCE(NULLIF(excluded.model, ''), camera_state.model),
			last_seen_at = COALESCE(excluded.last_seen_at, camera_state.last_seen_at),
			last_batch_json = excluded.last_batch_json,
			updated_at = excluded.updated_at`,
		st.CameraName, st.CameraSerial, st.Model, lastSeen, batch, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("upserting camera_state: %w", err)
	}
	return nil
}

// RecentTransfers returns the most recent transfer records for a camera.
func (s *Store) RecentTransfers(ctx context.Context, cameraName string, limit int) ([]TransferRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT camera_serial, dedup_key, camera_name, filename, byte_size, capture_unix, sha256, local_path, uploaded_at
		FROM transfers WHERE camera_name = ? ORDER BY uploaded_at DESC, rowid DESC LIMIT ?`, cameraName, limit)
	if err != nil {
		return nil, fmt.Errorf("querying recent transfers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []TransferRecord
	for rows.Next() {
		var t TransferRecord
		var bs, capU, upU int64
		if err := rows.Scan(&t.CameraSerial, &t.DedupKey, &t.CameraName, &t.Filename, &bs, &capU, &t.SHA256, &t.LocalPath, &upU); err != nil {
			return nil, err
		}
		t.ByteSize = uint64(bs)
		t.CaptureUnix = capU
		t.UploadedAt = time.Unix(upU, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Totals returns lifetime transfer count and total bytes uploaded by ptpdrop for a camera.
func (s *Store) Totals(ctx context.Context, cameraName string) (count int64, totalBytes int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(byte_size), 0) FROM transfers WHERE camera_name = ?`, cameraName).Scan(&count, &totalBytes)
	return count, totalBytes, err
}

// LoadObjectCache loads cached ObjectInfo entries keyed by handle for one camera serial.
func (s *Store) LoadObjectCache(ctx context.Context, serial string) (map[uint32]ptp.ObjectInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT handle, size, format, protection, assoc_type, parent, filename, capture_raw FROM object_cache WHERE camera_serial = ?`, serial)
	if err != nil {
		return nil, fmt.Errorf("querying object_cache: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[uint32]ptp.ObjectInfo{}
	for rows.Next() {
		var h, sz, fmtC, prot, assoc, parent int64
		var fn, capRaw string
		if err := rows.Scan(&h, &sz, &fmtC, &prot, &assoc, &parent, &fn, &capRaw); err != nil {
			return nil, err
		}
		out[uint32(h)] = ptp.ObjectInfo{
			StorageID:           0x00010001,
			Size:                uint64(sz),
			Format:              uint16(fmtC),
			ProtectionStatus:    uint16(prot),
			AssociationType:     uint16(assoc),
			Parent:              uint32(parent),
			Filename:            fn,
			CaptureDateRaw:      capRaw,
			ModificationDateRaw: capRaw,
		}
	}
	return out, rows.Err()
}

// ReplaceObjectCache atomically stores the current object metadata map for a camera serial.
func (s *Store) ReplaceObjectCache(ctx context.Context, serial string, objects map[uint32]ptp.ObjectInfo) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning object_cache tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM object_cache WHERE camera_serial = ?`, serial); err != nil {
		return fmt.Errorf("clearing object_cache: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO object_cache
		(handle, size, format, protection, assoc_type, parent, filename, capture_raw, camera_serial)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing object_cache insert: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for h, obj := range objects {
		if _, err := stmt.ExecContext(
			ctx,
			int64(h),
			int64(obj.Size),
			int(obj.Format),
			int(obj.ProtectionStatus),
			int(obj.AssociationType),
			int64(obj.Parent),
			obj.Filename,
			obj.CaptureDateRaw,
			serial,
		); err != nil {
			return fmt.Errorf("inserting object_cache row: %w", err)
		}
	}
	return tx.Commit()
}

// LoadDirOccupied returns a set of relative slash paths currently in dir_files for a camera.
func (s *Store) LoadDirOccupied(ctx context.Context, cameraName string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT rel_path FROM dir_files WHERE camera_name = ?`, cameraName)
	if err != nil {
		return nil, fmt.Errorf("querying dir_files paths: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[strings.ToLower(filepath.ToSlash(p))] = true
	}
	return out, rows.Err()
}
