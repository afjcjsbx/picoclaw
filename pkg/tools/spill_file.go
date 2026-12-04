package tools

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sipeed/picoclaw/pkg/redact"
)

// maxOutputSpillBytes caps the artifact written for oversized command output.
// Memory stays bounded by the in-memory window; the artifact keeps the
// beginning of the stream up to this limit.
const maxOutputSpillBytes = 5_000_000

// spillFile is the artifact that receives the full output stream of a command
// once its in-memory window overflows, up to a size cap. Foreground output and
// background session logs both spill through it. It does no locking: the owner
// serializes calls.
//
// The zero value is usable and spills into the temp artifact directory.
type spillFile struct {
	// dir is the preferred directory. Once the artifact exists it is the
	// directory actually used, which is tempArtifactDir when dir was not
	// writable.
	dir string
	// pattern is the os.CreateTemp pattern of the artifact name.
	pattern string
	// fixedPath opens this path instead of creating a temp artifact. It is
	// used by the durable session journal, which needs a stable file name.
	fixedPath string
	// limit caps the artifact size in bytes; zero means maxOutputSpillBytes.
	limit int64

	file   *os.File
	out    io.WriteCloser
	path   string
	size   int64
	capped bool
	// off is set once spilling failed or the artifact was closed, so it is
	// never restarted.
	off bool
}

// active reports whether the artifact is open and receiving output.
func (f *spillFile) active() bool { return f.file != nil }

// start creates the artifact and writes the stream seen so far. It does
// nothing when the artifact already exists or spilling was turned off; a
// failure turns it off.
func (f *spillFile) start(seen []byte) {
	if f.file != nil || f.off {
		return
	}
	file, dir, err := f.create()
	if err != nil {
		f.off = true
		return
	}
	f.file, f.dir, f.path, f.size = file, dir, file.Name(), 0
	// Redact registered credentials as they are written. The writer only holds
	// back enough bytes to catch a secret split across Write calls, so the
	// artifact never stores a configured credential.
	f.out = redact.Writer(file)
	f.write(seen)
}

func (f *spillFile) create() (*os.File, string, error) {
	if f.fixedPath != "" {
		dir := filepath.Dir(f.fixedPath)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, "", err
		}
		file, err := os.OpenFile(f.fixedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, "", err
		}
		return file, dir, nil
	}

	pattern := f.pattern
	if pattern == "" {
		pattern = "exec_*.log"
	}
	if f.dir != "" && os.MkdirAll(f.dir, 0o700) == nil {
		if file, err := os.CreateTemp(f.dir, pattern); err == nil {
			return file, f.dir, nil
		}
	}

	dir := tempArtifactDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, "", err
	}
	return file, dir, nil
}

// tempArtifactDir is the fallback for workspaces that cannot receive artifacts.
// Keeping spills in a dedicated directory lets the owner prune them with the
// same retention policy as workspace artifacts instead of leaking files in the
// system temp directory.
func tempArtifactDir() string {
	return filepath.Join(os.TempDir(), "picoclaw-artifacts", "tool")
}

// write appends p up to the size cap and marks the artifact capped when it
// reaches it. A disk error abandons the artifact: it must never stop the owner
// from draining the child's pipe.
func (f *spillFile) write(p []byte) {
	if f.file == nil || f.capped || len(p) == 0 {
		return
	}

	limit := f.limit
	if limit <= 0 {
		limit = maxOutputSpillBytes
	}
	budget := limit - f.size
	if budget <= 0 {
		f.capped = true
		return
	}
	if int64(len(p)) < budget {
		f.append(p)
		return
	}

	if !f.append(p[:budget]) {
		return
	}
	// Flush the redactor's carry before the marker: the marker is not
	// contiguous with the output, so a trailing fragment must not join it.
	if err := f.flush(); err != nil {
		f.abort()
		return
	}
	marker := fmt.Sprintf("\n... [spill capped at %s bytes] ...\n", formatCount64(limit))
	if _, err := io.WriteString(f.out, marker); err != nil {
		f.abort()
		return
	}
	f.capped = true
}

func (f *spillFile) append(p []byte) bool {
	if _, err := f.out.Write(p); err != nil {
		f.abort()
		return false
	}
	f.size += int64(len(p))
	return true
}

// flush writes the redactor's held-back tail without closing the artifact.
func (f *spillFile) flush() error {
	if flusher, ok := f.out.(interface{ Flush() error }); ok {
		return flusher.Flush()
	}
	return nil
}

// abort closes and removes the artifact and turns spilling off.
func (f *spillFile) abort() {
	if f.out != nil {
		_ = f.out.Close()
		f.out = nil
	}
	if f.file != nil {
		_ = f.file.Close()
		f.file = nil
	}
	if f.path != "" {
		_ = os.Remove(f.path)
		f.path = ""
	}
	f.size = 0
	f.off = true
}

// close releases the file handle and turns spilling off. The artifact stays on
// disk.
func (f *spillFile) close() error {
	f.off = true
	if f.file == nil {
		return nil
	}
	// Flush the redactor's tail before closing the file so a credential split
	// across the final Write is still masked.
	var flushErr error
	if f.out != nil {
		flushErr = f.out.Close()
		f.out = nil
	}
	err := f.file.Close()
	f.file = nil
	if flushErr != nil {
		return flushErr
	}
	return err
}
