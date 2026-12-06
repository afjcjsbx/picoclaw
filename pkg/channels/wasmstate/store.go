// Package wasmstate persists the host-side delivery state of one Wasm channel account.
package wasmstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/sipeed/picoclaw/pkg/fileutil"
)

// Place the databases under the existing protected plugin-data root. The
// leading dot keeps channel state separate from installed plugin directories.
const stateDirectory = "plugin-data/.channel-state"

const schema = `
CREATE TABLE IF NOT EXISTS poll_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    cursor TEXT NOT NULL,
    revision INTEGER NOT NULL
);
INSERT INTO poll_state (id, cursor, revision) VALUES (1, '', 0) ON CONFLICT(id) DO NOTHING;
CREATE TABLE IF NOT EXISTS inbox (
    sequence INTEGER PRIMARY KEY,
    id TEXT NOT NULL UNIQUE,
    chat_id TEXT NOT NULL,
    payload BLOB,
    reply_context BLOB,
    acked INTEGER NOT NULL DEFAULT 0 CHECK (acked IN (0, 1))
);
CREATE INDEX IF NOT EXISTS pending_inbox ON inbox(sequence) WHERE acked = 0;
CREATE INDEX IF NOT EXISTS inbox_reply ON inbox(chat_id, sequence) WHERE reply_context IS NOT NULL;
CREATE TABLE IF NOT EXISTS native_reply (
    chat_id TEXT PRIMARY KEY,
    reply_context BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS outbox (
    id TEXT PRIMARY KEY,
    attempt INTEGER NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('unknown', 'sent', 'rejected', 'retryable')),
    message_ids BLOB,
    finished INTEGER NOT NULL CHECK (finished IN (0, 1))
);
PRAGMA user_version = 1;
`

// Store holds an account's private database. It never logs stored values.
type Store struct {
	db         *sql.DB
	accountKey string
}

// Open creates or reopens delivery state for the named channel and account
// under the PicoClaw data home. SQLite serializes transactions across handles
// and processes. The caller owns the account's polling and dispatch loops.
func Open(ctx context.Context, home, channelID, accountID string) (*Store, error) {
	return open(ctx, home, channelID, accountID, true)
}

// OpenExisting opens an account database without creating it. A missing
// database returns an error matching os.ErrNotExist.
func OpenExisting(ctx context.Context, home, channelID, accountID string) (*Store, error) {
	return open(ctx, home, channelID, accountID, false)
}

func accountPath(home, channelID, accountID, suffix string) (string, string, error) {
	if home == "" || strings.TrimSpace(channelID) == "" || strings.TrimSpace(accountID) == "" ||
		strings.ContainsRune(channelID, 0) || strings.ContainsRune(accountID, 0) {
		return "", "", errors.New("delivery state requires a data home, channel ID and account ID")
	}
	account := sha256.Sum256([]byte(channelID + "\x00" + accountID))
	key := hex.EncodeToString(account[:])
	dir, err := filepath.Abs(filepath.Join(home, stateDirectory))
	if err != nil {
		return "", "", fmt.Errorf("resolve delivery state directory: %w", err)
	}
	return filepath.Join(dir, key+suffix), key, nil
}

func protectStateDirectory(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("create delivery state parent: %w", err)
	}
	if err := makePrivateDirectory(dir); err != nil {
		return fmt.Errorf("protect delivery state directory: %w", err)
	}
	return nil
}

// ReadCheckpoint reads the private native checkpoint or mode marker without opening SQLite.
func ReadCheckpoint(home, channelID, accountID string) ([]byte, error) {
	path, _, err := accountPath(home, channelID, accountID, ".checkpoint")
	if err != nil {
		return nil, err
	}
	if err := checkStateFile(path); err != nil {
		return nil, err
	}
	if err := protectStateDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// WriteCheckpoint atomically persists a private native checkpoint or mode marker.
func WriteCheckpoint(home, channelID, accountID string, data []byte) error {
	path, _, err := accountPath(home, channelID, accountID, ".checkpoint")
	if err != nil {
		return err
	}
	if err := protectStateDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

// LockPoll takes a nonblocking process-level lease for the given channel key.
// The lease lives in the private state directory and does not open SQLite.
func LockPoll(home, channelID, key string) (func(), error) {
	path, _, err := accountPath(home, channelID, key, ".poll-lock")
	if err != nil {
		return nil, err
	}
	if protectErr := protectStateDirectory(filepath.Dir(path)); protectErr != nil {
		return nil, protectErr
	}
	if prepareErr := prepareStateFile(path); prepareErr != nil {
		return nil, prepareErr
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockPollFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func open(ctx context.Context, home, channelID, accountID string, create bool) (*Store, error) {
	path, key, err := accountPath(home, channelID, accountID, ".sqlite3")
	if err != nil {
		return nil, err
	}
	if !create {
		if stateErr := checkStateFile(path); stateErr != nil {
			return nil, stateErr
		}
	}
	if !sqliteAvailable {
		return nil, errors.New("Wasm channel delivery requires SQLite support on this platform")
	}
	if protectErr := protectStateDirectory(filepath.Dir(path)); protectErr != nil {
		return nil, protectErr
	}
	if create {
		if prepareErr := prepareStateFile(path); prepareErr != nil {
			return nil, fmt.Errorf("prepare delivery state database: %w", prepareErr)
		}
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	uri := url.URL{Scheme: "file", Path: path}
	params := url.Values{
		"_pragma": {"busy_timeout(5000)", "synchronous(FULL)", "secure_delete(ON)"},
		"_txlock": {"immediate"},
	}
	if !create {
		params.Set("mode", "rw")
	}
	uri.RawQuery = params.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("open delivery state database: %w", err)
	}
	db.SetMaxOpenConns(1)
	store := &Store{db: db, accountKey: key}
	if err := store.initialize(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize delivery state database: %w", err)
	}
	return store, nil
}

func (s *Store) initialize(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
	case 1:
	default:
		return fmt.Errorf("unsupported delivery state schema version %d", version)
	}
	return tx.Commit()
}

func prepareStateFile(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		return f.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkStateFile(path)
}

func checkStateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("delivery state must be a regular file")
	}
	return checkPrivateFile(info)
}

// Close releases the account's database handle.
func (s *Store) Close() error { return s.db.Close() }
