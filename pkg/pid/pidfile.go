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

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const pidFileName = ".picoclaw.pid"

// TransportIPC identifies a gateway serving on its private local IPC endpoint.
const TransportIPC = "ipc"

var errInvalidPidFile = errors.New("invalid pid file")

// PidFileData is the JSON structure stored in the PID file.
type PidFileData struct {
	PID          int    `json:"pid"`
	Token        string `json:"token"`
	Version      string `json:"version"`
	Port         int    `json:"port,omitempty"`
	Host         string `json:"host,omitempty"`
	ProcessStart string `json:"process_start,omitempty"`
	Transport    string `json:"transport,omitempty"`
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

// NewToken returns a fresh random gateway token for runtimes that do not
// publish a PID file (for example forked A2A-only child processes).
func NewToken() string {
	return generateToken()
}

// WritePidFile creates (or overwrites) the PID file atomically.
// It returns an error if another gateway instance appears to be running
// (a valid PID file exists with a live process).
func WritePidFile(homePath, host string, port int) (*PidFileData, error) {
	return writePidFile(homePath, PidFileData{Host: host, Port: port})
}

// WriteIPCPidFile publishes the PID and bearer token after claiming the IPC endpoint.
func WriteIPCPidFile(homePath string) (*PidFileData, error) {
	return writePidFile(homePath, PidFileData{Transport: TransportIPC})
}

func writePidFile(homePath string, next PidFileData) (*PidFileData, error) {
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
		replacingOwnTCP := data.PID == os.Getpid() &&
			data.Transport != TransportIPC && next.Transport != TransportIPC
		if !replacingOwnTCP && isLiveGatewayPID(data) {
			return nil, fmt.Errorf("gateway is already running (PID: %d, version: %s)", data.PID, data.Version)
		}
	} else if !errors.Is(readErr, os.ErrNotExist) && !errors.Is(readErr, errInvalidPidFile) {
		return nil, fmt.Errorf("failed to read current gateway PID file: %w", readErr)
	}

	next.PID = os.Getpid()
	next.ProcessStart = processStart(next.PID)
	next.Version = config.GetVersion()
	next.Token = generateToken()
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

func isLiveGatewayPID(data *PidFileData) bool {
	id := data.PID
	if !isProcessRunning(id) {
		return false
	}
	// Prefer a process lifetime over a binary name. This also works for
	// renamed gateways and a stale record with our own recycled PID.
	if data.ProcessStart != "" {
		start := processStart(id)
		if start != "" {
			return start == data.ProcessStart
		}
		if id != 1 {
			return true
		}
	}
	// Legacy records and systems without process start information.
	if id == os.Getpid() {
		return true
	}
	matches, verified := picoclawProcess(id)
	// A leftover container PID 1 can identify the host's init. Only trust
	// PID 1 from another process if we can identify it as PicoClaw.
	return matches || (!verified && id != 1)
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
	pidPath := pidFilePath(homePath)
	// Writers replace the record atomically, so a live record can be read
	// even while a writer holds the sidecar or locking is unavailable.
	data, err := readPidFileUnlocked(pidPath)
	if err == nil && readableGatewayPID(data) {
		return data
	}
	if err == nil || errors.Is(err, errInvalidPidFile) {
		cleanStalePIDFile(homePath, pidPath)
	}
	return nil
}

func readableGatewayPID(data *PidFileData) bool {
	// For legacy TCP records the launcher verifies the gateway command
	// line and health response. A process name alone can reject wrappers.
	// Writers still require the stricter singleton check before replacing it.
	if data.ProcessStart == "" && data.Transport != TransportIPC && data.PID != 1 {
		return isProcessRunning(data.PID)
	}
	return isLiveGatewayPID(data)
}

func cleanStalePIDFile(homePath, pidPath string) {
	pidMu.Lock()
	defer pidMu.Unlock()
	release, err := lockPidFile(homePath)
	if err != nil {
		logger.Debugf("cannot lock stale gateway PID record for cleanup: %v", err)
		return
	}
	defer release()
	// A gateway may have replaced the record since the read above.
	data, err := readPidFileUnlocked(pidPath)
	if errors.Is(err, errInvalidPidFile) || (err == nil && !readableGatewayPID(data)) {
		_ = os.Remove(pidPath)
	}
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
