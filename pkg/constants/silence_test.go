package constants

import "testing"

func TestIsSilentReply(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "exact marker", text: "[SILENT]", want: true},
		{name: "trimmed", text: "  [SILENT]\n", want: true},
		{name: "lowercase", text: "[silent]", want: true},
		{name: "bracket padding", text: "[ SILENT ]", want: true},
		{name: "bare silent", text: "SILENT", want: true},
		{name: "no reply", text: "NO_REPLY", want: true},
		{name: "no reply with space", text: "NO REPLY", want: true},
		{name: "code wrapped", text: "`[SILENT]`", want: true},
		{name: "bold wrapped", text: "**[SILENT]**", want: true},
		{name: "trailing period", text: "[SILENT].", want: true},
		{name: "chinese marker", text: "[静默]", want: true},
		{name: "zero width inside", text: "[\u200bSILENT]", want: true},
		{name: "prose mention", text: "Use [SILENT] when nothing changed.", want: false},
		{name: "marker with note", text: "[SILENT] nothing new", want: false},
		{name: "marker mid reply", text: "line one\n[SILENT]\nline three", want: false},
		{name: "empty", text: "", want: false},
		{name: "whitespace", text: "  \n\t", want: false},
		{name: "format chars only", text: "\u200b\ufeff", want: false},
		{name: "malformed half bracket", text: "[SILENT", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsSilentReply(tt.text); got != tt.want {
				t.Fatalf("IsSilentReply(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestSilentReplySupported(t *testing.T) {
	tests := []struct {
		channel  string
		chatType string
		want     bool
	}{
		{channel: "telegram", chatType: "group", want: true},
		{channel: "telegram", chatType: "direct", want: false},
		{channel: "discord", chatType: "channel", want: true},
		{channel: "discord", chatType: "group", want: true},
		{channel: "discord", chatType: "direct", want: false},
		{channel: "slack", chatType: "channel", want: false},
		{channel: "telegram-work", chatType: "group", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.channel+"/"+tt.chatType, func(t *testing.T) {
			if got := SilentReplySupported(tt.channel, tt.chatType); got != tt.want {
				t.Fatalf("SilentReplySupported(%q, %q) = %v, want %v",
					tt.channel, tt.chatType, got, tt.want)
			}
		})
	}
}

func TestIsPartialSilentReply(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "opening bracket", text: "[", want: true},
		{name: "partial word", text: "[SIL", want: true},
		{name: "exact marker held until stream end", text: "[SILENT]", want: true},
		{name: "partial no reply", text: "NO_RE", want: true},
		{name: "real reply diverges", text: "Here is the answer.", want: false},
		{name: "reply starting with no diverges", text: "No way, that is wrong.", want: false},
		{name: "empty", text: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsPartialSilentReply(tt.text); got != tt.want {
				t.Fatalf("IsPartialSilentReply(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestStripTrailingSilentReply(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "marker on its own line",
			text: "Here is the answer.\n\n[SILENT]",
			want: "Here is the answer.",
		},
		{
			name: "marker directly after reply",
			text: "Here is the answer.\n[SILENT]",
			want: "Here is the answer.",
		},
		{
			name: "bare marker unchanged",
			text: "[SILENT]",
			want: "[SILENT]",
		},
		{
			name: "marker inside prose unchanged",
			text: "Use [SILENT]\nwhen nothing changed.",
			want: "Use [SILENT]\nwhen nothing changed.",
		},
		{
			name: "ordinary reply unchanged",
			text: "Here is the answer.",
			want: "Here is the answer.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StripTrailingSilentReply(tt.text); got != tt.want {
				t.Fatalf("StripTrailingSilentReply(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}
