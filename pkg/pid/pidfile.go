package pid

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/fileutil"
	"github.com/sipeed/picoclaw/pkg/logger"
)

const pidFileName = ".picoclaw.pid"

// TransportIPC identifies a gateway serving on its private local IPC endpoint.
const TransportIPC = "ipc"

var errInvalidPidFile = errors.New("invalid pid file")

// PidFileData is the JSON structure stored in the PID file.
type PidFileData struct {
	PID       int    `json:"pid"`
	Token     string `json:"token"`
	Version   string `json:"version"`
	Port      int    `json:"port,omitempty"`
	Host      string `json:"host,omitempty"`
	Transport string `json:"transport,omitempty"`
}

var pidMu sync.Mutex

// pidFilePath returns the absolute path for the PID file given the home directory.
func pidFilePath(homePath string) string {
	return filepath.Join(homePath, pidFileName)
}

// generateToken creates a cryptographically random 32-character hex token.
func generateToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// Fallback to something pseudo-random if crypto/rand fails
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// WriteIPCPidFile publishes the PID and bearer token after claiming the IPC endpoint.
func WriteIPCPidFile(homePath string) (*PidFileData, error) {
	pidMu.Lock()
	defer pidMu.Unlock()

	if err := os.MkdirAll(homePath, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create pid directory: %w", err)
	}
	release, err := lockPidFile(homePath)
	if err != nil {
		return nil, fmt.Errorf("failed to lock gateway PID file: %w", err)
	}
	defer release()

	pidPath := pidFilePath(homePath)

	// Check for existing PID file → singleton enforcement.
	if data, readErr := readPidFileUnlocked(pidPath); readErr == nil {
		if isProcessRunning(data.PID) && (data.PID != 1 || isPicoclawProcess(data.PID)) {
			return nil, fmt.Errorf(
				"gateway PID file belongs to a live process (PID: %d, version: %s)",
				data.PID,
				data.Version,
			)
		}
		logger.Warnf("replacing stale gateway PID record for PID %d", data.PID)
	} else if !errors.Is(readErr, os.ErrNotExist) && !errors.Is(readErr, errInvalidPidFile) {
		return nil, fmt.Errorf("failed to read current gateway PID file: %w", readErr)
	}

	next := PidFileData{PID: os.Getpid(), Version: config.GetVersion(), Token: generateToken(), Transport: TransportIPC}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal pid file: %w", err)
	}

	if err := fileutil.WriteFileAtomic(pidPath, raw, 0o600); err != nil {
		return nil, fmt.Errorf("failed to write pid file: %w", err)
	}
	logger.Debugf("wrote pid file: %s success", pidPath)

	return &next, nil
}

// Lock the stable sidecar while replacing or removing PID metadata. A lock
// on the PID file itself would belong to the old inode after an atomic rename.
func lockPidFile(homePath string) (func(), error) {
	lock, err := os.OpenFile(pidFilePath(homePath)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockPIDHandle(lock); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return func() { _ = lock.Close() }, nil
}

// ReadPidFileWithCheck reads the PID file and additionally checks if
// the recorded process is still alive. Returns nil if the file is
// missing, unreadable, or the process has exited.
func ReadPidFileWithCheck(homePath string) *PidFileData {
	pidMu.Lock()
	defer pidMu.Unlock()

	pidPath := pidFilePath(homePath)
	if _, err := os.Stat(pidPath); err != nil {
		return nil
	}
	release, err := lockPidFile(homePath)
	if err != nil {
		return nil
	}
	defer release()
	data, err := readPidFileUnlocked(pidPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		if errors.Is(err, errInvalidPidFile) {
			logger.Warnf("invalid pid file, remove it: %s (%v)", pidPath, err)
			_ = os.Remove(pidPath)
			return nil
		}
		logger.Debugf("failed to read pid file: %s", err)
		return nil
	}

	// Treat PID 1 as stale when we are not PID 1 ourselves (container
	// leftover on a shared volume — host PID 1 is init, not gateway).
	if data.PID == 1 && os.Getpid() != 1 && (data.Transport != TransportIPC || !isPicoclawProcess(data.PID)) {
		logger.Debugf("stale container PID 1, remove pid file: %s", pidPath)
		os.Remove(pidPath)
		return nil
	}

	if !isProcessRunning(data.PID) {
		logger.Debugf("process not running, remove pid file: %s", pidPath)
		os.Remove(pidPath)
		return nil
	}

	return data
}

// RemovePidFile deletes the PID file (e.g. on graceful shutdown).
func RemovePidFile(homePath string) {
	pidMu.Lock()
	defer pidMu.Unlock()

	pidPath := pidFilePath(homePath)
	if _, err := os.Stat(pidPath); err != nil {
		return
	}
	release, err := lockPidFile(homePath)
	if err != nil {
		return
	}
	defer release()
	// Only remove if the PID matches our own process (avoid deleting
	// a file that belongs to a newer gateway instance).
	if data, err := readPidFileUnlocked(pidPath); err == nil {
		if data.PID != os.Getpid() {
			return
		}
	}

	logger.Infof("remove pid file: %s", pidPath)
	os.Remove(pidPath)
}

// RemovePidFileIfPID deletes the PID file only when the recorded PID matches
// expectedPID. It returns true when the file is removed successfully.
func RemovePidFileIfPID(homePath string, expectedPID int) bool {
	return removeMatching(homePath, expectedPID, "")
}

// RemovePidFileIfMatch removes only the PID file for the supplied gateway run.
func RemovePidFileIfMatch(homePath string, expectedPID int, token string) bool {
	if token == "" {
		return false
	}
	return removeMatching(homePath, expectedPID, token)
}

func removeMatching(homePath string, expectedPID int, token string) bool {
	if expectedPID <= 0 {
		return false
	}

	pidMu.Lock()
	defer pidMu.Unlock()
	release, err := lockPidFile(homePath)
	if err != nil {
		return false
	}
	defer release()

	pidPath := pidFilePath(homePath)
	data, err := readPidFileUnlocked(pidPath)
	if err != nil {
		return false
	}
	if data.PID != expectedPID || (token != "" && data.Token != token) {
		return false
	}
	if err := os.Remove(pidPath); err != nil {
		return false
	}
	return true
}

// readPidFileUnlocked reads the PID file without acquiring the lock.
// Caller must hold pidMu.
func readPidFileUnlocked(pidPath string) (*PidFileData, error) {
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return nil, err
	}

	var data PidFileData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidPidFile, err)
	}

	// Validate PID is a positive integer.
	if data.PID <= 0 {
		return nil, fmt.Errorf("%w: pid=%d", errInvalidPidFile, data.PID)
	}

	return &data, nil
}
