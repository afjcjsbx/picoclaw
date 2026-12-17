package backupcmd

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	backuppkg "github.com/afjcjsbx/picoclaw/pkg/backup"
)

func TestFormatProgress(t *testing.T) {
	require.Equal(t, "Scanning: 1 file, 12 B", formatProgress(backuppkg.ProgressEvent{
		Phase: backuppkg.PhaseScan, Files: 1, Bytes: 12,
	}))
	require.Equal(t, "Writing: 1/2 files (50%), 12 B/24 B", formatProgress(backuppkg.ProgressEvent{
		Phase: backuppkg.PhaseWrite, Files: 1, TotalFiles: 2, Bytes: 12, TotalBytes: 24,
	}))
	require.Empty(t, formatProgress(backuppkg.ProgressEvent{Phase: backuppkg.PhaseScan}))
}

func TestProgressPrinterWritesFinalLines(t *testing.T) {
	var output bytes.Buffer
	printer := newProgressPrinter(&output)
	printer.Update(backuppkg.ProgressEvent{
		Phase: backuppkg.PhaseScan, Files: 2, Bytes: 20, Done: true,
	})
	printer.Update(backuppkg.ProgressEvent{
		Phase: backuppkg.PhaseWrite, Files: 2, TotalFiles: 2, Bytes: 20, TotalBytes: 20, Done: true,
	})
	printer.Finish()

	require.Contains(t, output.String(), "Scanning: 2 files, 20 B\n")
	require.Contains(t, output.String(), "Writing: 2/2 files (100%), 20 B/20 B\n")
}
