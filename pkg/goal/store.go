// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package goal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
)

var (
	ErrStateTooLarge = errors.New("goal state file exceeds size cap")
	ErrStateCorrupt  = errors.New("goal state file is corrupt")
)

// FileStore keeps one tiny JSON file per session under
// <workspace>/state/goals/<sha256(session_key)>.json.
type FileStore struct {
	dir     string
	durable bool
}

func NewFileStore(workspace string, durable bool) *FileStore {
	return &FileStore{
		dir:     filepath.Join(workspace, "state", "goals"),
		durable: durable,
	}
}

func (s *FileStore) path(sessionKey string) string {
	sum := sha256.Sum256([]byte(sessionKey))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:])+".json")
}

func (s *FileStore) Has(sessionKey string) bool {
	if s == nil || sessionKey == "" {
		return false
	}
	info, err := os.Stat(s.path(sessionKey))
	return err == nil && !info.IsDir()
}

// Load returns (nil, nil) when the session has no goal file. Corrupt or
// oversized files return an error and are treated as absent by callers.
func (s *FileStore) Load(sessionKey string) (*State, error) {
	if s == nil || sessionKey == "" {
		return nil, nil
	}
	f, err := os.Open(s.path(sessionKey))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, MaxStateFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxStateFileBytes {
		return nil, ErrStateTooLarge
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStateCorrupt, err)
	}
	return &st, nil
}

func (s *FileStore) Save(sessionKey string, st *State) error {
	if s == nil || sessionKey == "" {
		return fmt.Errorf("goal store: empty session key")
	}
	if st == nil {
		return fmt.Errorf("goal store: nil state")
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(data) > MaxStateFileBytes {
		return ErrStateTooLarge
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if s.durable {
		return fileutil.WriteFileAtomic(s.path(sessionKey), data, 0o600)
	}
	return fileutil.WriteFileAtomicNoSync(s.path(sessionKey), data, 0o600)
}

func (s *FileStore) Delete(sessionKey string) error {
	if s == nil || sessionKey == "" {
		return nil
	}
	err := os.Remove(s.path(sessionKey))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
