package constants

import "testing"

func TestSessionListed(t *testing.T) {
	tests := []struct {
		name    string
		channel string
		chatID  string
		allowed []string
		want    bool
	}{
		{"empty channel never matches", "", "", []string{"*"}, false},
		{"wildcard", "telegram", "42", []string{"*"}, true},
		{"whole channel", "telegram", "42", []string{"telegram"}, true},
		{"single chat", "telegram", "42", []string{"telegram:42"}, true},
		{"other chat of the channel", "telegram", "43", []string{"telegram:42"}, false},
		{"other channel", "discord", "42", []string{"telegram", "telegram:42"}, false},
		{"entries are trimmed", "telegram", "42", []string{" telegram:42 "}, true},
		{"blank entries are ignored", "telegram", "42", []string{"", "  "}, false},
		{"no entries", "telegram", "42", nil, false},
		{"channel without chat", "pico", "", []string{"pico"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SessionListed(tt.channel, tt.chatID, tt.allowed); got != tt.want {
				t.Fatalf("SessionListed(%q, %q, %v) = %v, want %v", tt.channel, tt.chatID, tt.allowed, got, tt.want)
			}
		})
	}
}
