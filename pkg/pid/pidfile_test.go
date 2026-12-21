package pid

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// tmpDir returns a clean temporary directory for a test.
func tmpDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pidtest-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// TestGenerateToken verifies that generateToken produces a 32-character hex string.
func TestGenerateToken(t *testing.T) {
	token := generateToken()
	if len(token) != 32 {
		t.Errorf("expected token length 32, got %d (token: %q)", len(token), token)
	}
	// Verify all characters are valid hex.
	for _, c := range token {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			t.Errorf("token contains non-hex character: %c", c)
		}
	}
}

// TestGenerateTokenUniqueness checks that two consecutive tokens differ.
func TestGenerateTokenUniqueness(t *testing.T) {
	a := generateToken()
	b := generateToken()
	if a == b {
		t.Error("two consecutive tokens should not be equal")
	}
}

// TestPidFilePath returns the expected path.
func TestPidFilePath(t *testing.T) {
	dir := tmpDir(t)
	got := pidFilePath(dir)
	want := filepath.Join(dir, pidFileName)
	if got != want {
		t.Errorf("pidFilePath(%q) = %q, want %q", dir, got, want)
	}
}

// TestWritePidFile creates a PID file and verifies its contents.
func TestWritePidFile(t *testing.T) {
	dir := tmpDir(t)
	data, err := WritePidFile(dir, "127.0.0.1", 18790)
	if err != nil {
		t.Fatalf("WritePidFile failed: %v", err)
	}

	if data.PID != os.Getpid() {
		t.Errorf("PID = %d, want %d", data.PID, os.Getpid())
	}
	if data.Host != "127.0.0.1" {
		t.Errorf("Host = %q, want %q", data.Host, "127.0.0.1")
	}
	if data.Port != 18790 {
		t.Errorf("Port = %d, want %d", data.Port, 18790)
	}
	if len(data.Token) != 32 {
		t.Errorf("Token length = %d, want 32", len(data.Token))
	}

	// Verify the file exists and can be unmarshalled.
	raw, err := os.ReadFile(filepath.Join(dir, pidFileName))
	if err != nil {
		t.Fatalf("failed to read pid file: %v", err)
	}

	var fileData PidFileData
	if err = json.Unmarshal(raw, &fileData); err != nil {
		t.Fatalf("failed to unmarshal pid file: %v", err)
	}
	if fileData.PID != data.PID || fileData.Token != data.Token {
		t.Error("file data mismatch")
	}

	// Verify file permissions (owner-only read/write).
	info, err := os.Stat(filepath.Join(dir, pidFileName))
	if err != nil {
		t.Fatalf("failed to stat pid file: %v", err)
	}
	perm := info.Mode().Perm()
	// Windows reports the DOS read-only bit through FileMode; access is
	// determined by ACLs, so the POSIX permission assertion is Unix-only.
	if runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("file permission = %o, want 0600", perm)
	}
}

func TestWriteIPCPidFileKeepsLiveTransportAndRequiresMatchingToken(t *testing.T) {
	dir := t.TempDir()
	tcp, err := WritePidFile(dir, "127.0.0.1", 18790)
	if err != nil {
		t.Fatal(err)
	}
	if _, writeErr := WriteIPCPidFile(dir); writeErr == nil {
		t.Fatal("IPC startup overwrote the live TCP record")
	}
	if !RemovePidFileIfMatch(dir, tcp.PID, tcp.Token) {
		t.Fatal("could not retire TCP record")
	}

	ipc, err := WriteIPCPidFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ipc.Transport != TransportIPC || ipc.Host != "" || ipc.Port != 0 || ipc.Token == "" {
		t.Fatal("IPC record is missing its transport marker or contains a TCP address")
	}
	if _, err := WritePidFile(dir, "127.0.0.1", 18790); err == nil {
		t.Fatal("TCP startup overwrote the live IPC record")
	}
	if RemovePidFileIfMatch(dir, ipc.PID, tcp.Token) {
		t.Fatal("cleanup for the earlier gateway deleted the active record")
	}
	if !RemovePidFileIfMatch(dir, ipc.PID, ipc.Token) {
		t.Fatal("active IPC record was not removed")
	}
}

// TestWritePidFileOverwrite writes twice and verifies the PID file is replaced.
func TestWritePidFileOverwrite(t *testing.T) {
	dir := tmpDir(t)

	data1, err := WritePidFile(dir, "0.0.0.0", 18790)
	if err != nil {
		t.Fatalf("first WritePidFile failed: %v", err)
	}

	// Second write should succeed because the PID matches our process.
	data2, err := WritePidFile(dir, "0.0.0.0", 18800)
	if err != nil {
		t.Fatalf("second WritePidFile failed: %v", err)
	}

	if data2.Token == data1.Token {
		t.Error("token should change on re-write")
	}
	if data2.Port != 18800 {
		t.Errorf("Port = %d, want 18800", data2.Port)
	}
}

// TestWritePidFileStalePID writes a PID file with a non-running PID, then
// verifies WritePidFile cleans it up and writes a new one.
func TestWritePidFileStalePID(t *testing.T) {
	dir := tmpDir(t)

	// Write a PID file with a PID that almost certainly doesn't exist.
	stale := PidFileData{PID: 99999999, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(stale, "", "  ")
	os.WriteFile(filepath.Join(dir, pidFileName), raw, 0o600)

	data, err := WritePidFile(dir, "127.0.0.1", 18790)
	if err != nil {
		t.Fatalf("WritePidFile with stale PID failed: %v", err)
	}
	if data.PID != os.Getpid() {
		t.Errorf("PID = %d, want %d", data.PID, os.Getpid())
	}
}

func TestWritePidFileReplacesReusedPIDAcrossTransports(t *testing.T) {
	reusedPID := os.Getppid()
	matches, verified := picoclawProcess(reusedPID)
	if !isProcessRunning(reusedPID) || !verified || matches {
		t.Skip("test parent is not an identifiable unrelated live process")
	}

	for _, tc := range []struct {
		name     string
		previous string
		next     string
	}{
		{name: "IPC to TCP", previous: TransportIPC},
		{name: "IPC to IPC", previous: TransportIPC, next: TransportIPC},
		{name: "TCP to IPC", next: TransportIPC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			raw, err := json.Marshal(PidFileData{PID: reusedPID, Transport: tc.previous})
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(pidFilePath(dir), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			record := PidFileData{Transport: tc.next}
			if tc.next != TransportIPC {
				record.Host, record.Port = "127.0.0.1", 18790
			}
			data, err := writePidFile(dir, record)
			if err != nil {
				t.Fatal(err)
			}
			if data.PID != os.Getpid() || data.Transport != tc.next {
				t.Fatalf("record has PID %d and transport %q", data.PID, data.Transport)
			}
		})
	}
}

// TestReadPidFileWithCheck verifies reading a valid PID file for the current process.
func TestReadPidFileWithCheck(t *testing.T) {
	dir := tmpDir(t)

	// Some sandboxed environments (e.g. macOS test runner) may restrict
	// signal(0), causing isProcessRunning(getpid()) to return false.
	if !isProcessRunning(os.Getpid()) {
		t.Skip("skipping: isProcessRunning(getpid()) is false in this environment")
	}

	written, err := WritePidFile(dir, "127.0.0.1", 18790)
	if err != nil {
		t.Fatalf("WritePidFile failed: %v", err)
	}

	read := ReadPidFileWithCheck(dir)
	if read == nil {
		t.Fatal("ReadPidFileWithCheck returned nil for current process")
	}
	if read.PID != written.PID || read.Token != written.Token {
		t.Error("read data doesn't match written data")
	}
}

// TestReadPidFileWithCheckNonexistent returns nil for missing file.
func TestReadPidFileWithCheckNonexistent(t *testing.T) {
	dir := tmpDir(t)
	data := ReadPidFileWithCheck(dir)
	if data != nil {
		t.Error("expected nil for nonexistent PID file")
	}
}

func TestReadPidFileWithCheckDoesNotNeedLock(t *testing.T) {
	dir := t.TempDir()
	written, err := WriteIPCPidFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := pidFilePath(dir) + ".lock"
	if err = os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}

	if got := ReadPidFileWithCheck(dir); got == nil || got.PID != written.PID || got.Token != written.Token {
		t.Fatal("the PID record must remain readable when its sidecar cannot be locked")
	}
}

// TestReadPidFileWithCheckStalePID auto-cleans a PID file whose process is dead.
func TestReadPidFileWithCheckStalePID(t *testing.T) {
	dir := tmpDir(t)

	stale := PidFileData{PID: 99999999, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(stale, "", "  ")
	os.WriteFile(filepath.Join(dir, pidFileName), raw, 0o600)

	data := ReadPidFileWithCheck(dir)
	if data != nil {
		t.Error("expected nil for stale PID")
	}

	// File should be cleaned up.
	if _, err := os.Stat(filepath.Join(dir, pidFileName)); !os.IsNotExist(err) {
		t.Error("stale PID file should be removed")
	}
}

// TestReadPidFileWithCheckInvalidFile auto-cleans malformed PID file.
func TestReadPidFileWithCheckInvalidFile(t *testing.T) {
	dir := tmpDir(t)
	path := filepath.Join(dir, pidFileName)
	os.WriteFile(path, []byte("not json"), 0o600)

	data := ReadPidFileWithCheck(dir)
	if data != nil {
		t.Error("expected nil for malformed pid file")
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("malformed PID file should be removed")
	}
}

// TestRemovePidFile removes the PID file for the current process.
func TestRemovePidFile(t *testing.T) {
	dir := tmpDir(t)

	if _, err := WritePidFile(dir, "127.0.0.1", 18790); err != nil {
		t.Fatalf("WritePidFile failed: %v", err)
	}

	RemovePidFile(dir)

	if _, err := os.Stat(filepath.Join(dir, pidFileName)); !os.IsNotExist(err) {
		t.Error("PID file should be removed")
	}
}

// TestRemovePidFileDifferentPID does not remove a PID file owned by another process.
func TestRemovePidFileDifferentPID(t *testing.T) {
	dir := tmpDir(t)

	other := PidFileData{PID: 99999999, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(other, "", "  ")
	os.WriteFile(filepath.Join(dir, pidFileName), raw, 0o600)

	RemovePidFile(dir)

	if _, err := os.Stat(filepath.Join(dir, pidFileName)); os.IsNotExist(err) {
		t.Error("PID file should NOT be removed (different PID)")
	}
}

// TestRemovePidFileNonexistent does not error on missing file.
func TestRemovePidFileNonexistent(t *testing.T) {
	dir := tmpDir(t)
	// Should not panic or error.
	RemovePidFile(dir)
}

func TestRemovePidFileIfPID(t *testing.T) {
	dir := tmpDir(t)

	other := PidFileData{PID: 99999999, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(other, "", "  ")
	path := filepath.Join(dir, pidFileName)
	os.WriteFile(path, raw, 0o600)

	removed := RemovePidFileIfPID(dir, 99999999)
	if !removed {
		t.Fatal("expected RemovePidFileIfPID to remove matching pid file")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("PID file should be removed for matching expected PID")
	}
}

func TestRemovePidFileIfPIDMismatch(t *testing.T) {
	dir := tmpDir(t)

	other := PidFileData{PID: 99999999, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(other, "", "  ")
	path := filepath.Join(dir, pidFileName)
	os.WriteFile(path, raw, 0o600)

	removed := RemovePidFileIfPID(dir, 88888888)
	if removed {
		t.Fatal("expected RemovePidFileIfPID to keep non-matching pid file")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Error("PID file should NOT be removed for mismatching expected PID")
	}
}

// TestWritePidFileContainerPID1 verifies that a leftover PID file with PID 1
// (typical container entrypoint) is treated as stale and overwritten.
func TestWritePidFileContainerPID1(t *testing.T) {
	dir := tmpDir(t)

	stale := PidFileData{PID: 1, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(stale, "", "  ")
	os.WriteFile(filepath.Join(dir, pidFileName), raw, 0o600)

	data, err := WritePidFile(dir, "127.0.0.1", 18790)
	if err != nil {
		t.Fatalf("WritePidFile should treat PID 1 as stale, got error: %v", err)
	}
	if data.PID != os.Getpid() {
		t.Errorf("PID = %d, want %d", data.PID, os.Getpid())
	}
}

// TestReadPidFileWithCheckContainerPID1 verifies that a leftover PID file
// with PID 1 is treated as stale and cleaned up.
func TestReadPidFileWithCheckContainerPID1(t *testing.T) {
	if os.Getpid() == 1 {
		t.Skip("test not meaningful when running as PID 1")
	}
	dir := tmpDir(t)

	stale := PidFileData{PID: 1, Token: "deadbeef12345678deadbeef12345678"}
	raw, _ := json.MarshalIndent(stale, "", "  ")
	os.WriteFile(filepath.Join(dir, pidFileName), raw, 0o600)

	data := ReadPidFileWithCheck(dir)
	if data != nil {
		t.Error("expected nil for PID 1 leftover")
	}

	if _, err := os.Stat(filepath.Join(dir, pidFileName)); !os.IsNotExist(err) {
		t.Error("PID 1 leftover file should be removed")
	}
}

// TestReadPidFileUnlockedInvalidJSON returns error for malformed content.
func TestReadPidFileUnlockedInvalidJSON(t *testing.T) {
	dir := tmpDir(t)
	path := filepath.Join(dir, pidFileName)
	os.WriteFile(path, []byte("not json"), 0o600)

	_, err := readPidFileUnlocked(path)
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

// TestReadPidFileUnlockedInvalidPID returns error for non-positive PID.
func TestReadPidFileUnlockedInvalidPID(t *testing.T) {
	dir := tmpDir(t)
	path := filepath.Join(dir, pidFileName)
	os.WriteFile(path, []byte(`{"pid": -1, "token": "a"}`), 0o600)

	_, err := readPidFileUnlocked(path)
	if err == nil {
		t.Error("expected error for invalid PID")
	}
}

func TestRecycledGatewayProcessStart(t *testing.T) {
	if processStart(os.Getpid()) == "" {
		t.Skip("process start unavailable")
	}
	dir := t.TempDir()
	stale := PidFileData{PID: os.Getpid(), ProcessStart: "previous-lifetime", Transport: TransportIPC}
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(pidFilePath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	current, err := WriteIPCPidFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if current.ProcessStart == "" || !isLiveGatewayPID(current) {
		t.Fatal("missing live process identity")
	}
	if _, err = WritePidFile(dir, "127.0.0.1", 18790); err == nil {
		t.Fatal("live IPC gateway replaced")
	}
}

func TestPIDSidecarContention(t *testing.T) {
	const key = "PICOCLAW_TEST_LOCKED_PID_HOME"
	if dir := os.Getenv(key); dir != "" {
		if release, err := lockPidFile(dir); err == nil {
			release()
			t.Fatal("second process acquired the writer lock")
		}
		got := ReadPidFileWithCheck(dir)
		if got == nil || got.PID != os.Getppid() || got.Transport != TransportIPC {
			t.Fatal("reader failed to identify the running gateway under contention")
		}
		return
	}
	dir := t.TempDir()
	if _, err := WriteIPCPidFile(dir); err != nil {
		t.Fatal(err)
	}
	release, err := lockPidFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPIDSidecarContention$")
	cmd.Env = append(os.Environ(), key+"="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
}

func TestReadLegacyTCPRecordDefersIdentityToLauncher(t *testing.T) {
	parent := os.Getppid()
	if parent <= 1 || !isProcessRunning(parent) {
		t.Skip("no live parent process")
	}
	dir := t.TempDir()
	raw, err := json.Marshal(PidFileData{PID: parent, Port: 18790})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(pidFilePath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPidFileWithCheck(dir); got == nil || got.PID != parent {
		t.Fatal("legacy TCP record discarded before launcher verification")
	}
}
