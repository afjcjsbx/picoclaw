package goal

import (
	"strings"
	"testing"
)

func TestParseCommand(t *testing.T) {
	tests := []struct {
		name     string
		arg      string
		want     Command
		wantErr  bool
		maxChars int
	}{
		{name: "empty status", arg: "", want: Command{Action: ActionStatus}},
		{name: "status", arg: "status", want: Command{Action: ActionStatus}},
		{name: "show", arg: "SHOW", want: Command{Action: ActionStatus}},
		{name: "status trailing", arg: "status now", want: Command{Action: ActionStatus, Ignored: "now"}},
		{name: "pause", arg: "pause", want: Command{Action: ActionPause}},
		{name: "pause trailing", arg: "pause now", want: Command{Action: ActionPause, Ignored: "now"}},
		{name: "resume", arg: "resume", want: Command{Action: ActionResume}},
		{name: "continue count", arg: "continue 30", want: Command{Action: ActionResume, MaxTurns: 30}},
		{
			name: "resume invalid text ignored",
			arg:  "resume last goal",
			want: Command{Action: ActionResume, Ignored: "last goal"},
		},
		{name: "resume zero rejected", arg: "resume 0", wantErr: true},
		{name: "resume over max rejected", arg: "resume 1001", wantErr: true},
		{name: "clear", arg: "clear", want: Command{Action: ActionClear}},
		{name: "stop alias", arg: "stop", want: Command{Action: ActionClear}},
		{name: "done alias", arg: "done", want: Command{Action: ActionClear}},
		{
			name: "clear with words is goal text",
			arg:  "clear the cache",
			want: Command{Action: ActionSet, Goal: "clear the cache"},
		},
		{name: "set goal", arg: "fix all tests", want: Command{Action: ActionSet, Goal: "fix all tests"}},
		{
			name: "escape control word",
			arg:  "-- pause the cron",
			want: Command{Action: ActionSet, Goal: "pause the cron"},
		},
		{name: "escape bare --", arg: "--", wantErr: true},
		{name: "double dash no space is goal", arg: "--foo", want: Command{Action: ActionSet, Goal: "--foo"}},
		{name: "goal too long", arg: strings.Repeat("a", 11), wantErr: true, maxChars: 10},
		{name: "empty escaped goal", arg: "--    ", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseCommand(tt.arg, tt.maxChars)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseCommand(%q) = %+v, want error", tt.arg, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCommand(%q) error = %v", tt.arg, err)
			}
			if got != tt.want {
				t.Fatalf("ParseCommand(%q) = %+v, want %+v", tt.arg, got, tt.want)
			}
		})
	}
}

func TestIsSafeWhileBusy(t *testing.T) {
	safe := []string{"", "status", "show", "pause", "clear", "status foo", "pause now"}
	for _, arg := range safe {
		if !IsSafeWhileBusy(arg) {
			t.Errorf("IsSafeWhileBusy(%q) = false, want true", arg)
		}
	}
	unsafe := []string{"fix tests", "resume", "continue 5", "-- pause", "clear foo", "resume bad"}
	for _, arg := range unsafe {
		if IsSafeWhileBusy(arg) {
			t.Errorf("IsSafeWhileBusy(%q) = true, want false", arg)
		}
	}
}

func TestAppendIgnoredNote(t *testing.T) {
	if got := AppendIgnoredNote("paused", ""); got != "paused" {
		t.Fatalf("got %q", got)
	}
	got := AppendIgnoredNote("paused", "now")
	if !strings.Contains(got, `"now"`) || !strings.Contains(got, "/goal -- <text>") {
		t.Fatalf("note = %q", got)
	}
}
