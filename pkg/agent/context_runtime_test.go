package agent

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/constants"
)

func TestBuildDynamicContextIncludesHostResources(t *testing.T) {
	got := (&ContextBuilder{}).buildDynamicContext("", "", "", "", "", false)
	if !strings.Contains(got, fmt.Sprintf("%d logical CPUs", runtime.NumCPU())) {
		t.Errorf("runtime context %q does not include the logical CPU count", got)
	}
	if ram := totalSystemMemory(); ram > 0 {
		want := formatSystemMemory(ram)
		if !strings.Contains(got, want) {
			t.Errorf("runtime context %q does not include %q", got, want)
		}
	}
}

func TestBuildDynamicContextCronSilentHint(t *testing.T) {
	tests := []struct {
		name       string
		senderID   string
		sessionKey string
		scheduled  bool
		want       bool
	}{
		{name: "cron root run", senderID: "cron", sessionKey: "agent:cron-job-1-run-1", scheduled: true, want: true},
		{
			name:       "session-bound scheduled run",
			senderID:   "cron",
			sessionKey: "sk_v1_conversation",
			scheduled:  true,
			want:       true,
		},
		{name: "user continuing a cron session", senderID: "user1", sessionKey: "agent:cron-job-1-run-1", want: false},
		{name: "subagent of a cron turn", senderID: "cron", sessionKey: "subagent-1", want: false},
		{name: "normal chat", senderID: "user1", sessionKey: "telegram:chat-1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := (&ContextBuilder{}).buildDynamicContext(
				"telegram", "chat-1", tt.senderID, "", tt.sessionKey, tt.scheduled,
			)
			hasHint := strings.Contains(got, "## Scheduled Run")
			if hasHint != tt.want {
				t.Fatalf("cron hint present = %v, want %v in %q", hasHint, tt.want, got)
			}
			if tt.want && !strings.Contains(got, constants.CronSilentMarker) {
				t.Fatalf("cron hint missing marker %q: %q", constants.CronSilentMarker, got)
			}
		})
	}
}

func TestFormatSystemMemory(t *testing.T) {
	for _, tt := range []struct {
		name string
		ram  uint64
		want string
	}{
		{name: "below 1 GiB", ram: 512 << 20, want: "512.0 MiB RAM"},
		{name: "at 1 GiB", ram: 1 << 30, want: "1.0 GiB RAM"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatSystemMemory(tt.ram); got != tt.want {
				t.Errorf("formatSystemMemory(%d) = %q, want %q", tt.ram, got, tt.want)
			}
		})
	}
}
