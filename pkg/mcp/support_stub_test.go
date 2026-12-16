//go:build no_mcp

package mcp

import "testing"

func TestSupportStubReportsUnavailable(t *testing.T) {
	if Supported {
		t.Fatal("Supported = true in a no_mcp build")
	}
	response := BuildDashboardResponse(true, true, Supported, nil)
	if response.RuntimeAvailable {
		t.Fatal("RuntimeAvailable = true in a no_mcp build")
	}
	if !response.Enabled {
		t.Fatal("Enabled = false, want the configured value to be preserved")
	}
}
