package x402

import (
	"net/http"
	"testing"
)

func TestParseReturnsChallengeOn402(t *testing.T) {
	header := http.Header{"Payment-Required": []string{"base64encodedvalue"}}
	body := []byte(`{"x402Version":2,"accepts":[]}`)

	challenge := Parse(header, body)
	if challenge == nil {
		t.Fatal("expected challenge, got nil")
	}
	if challenge.Header != "base64encodedvalue" {
		t.Errorf("Header = %q, want base64encodedvalue", challenge.Header)
	}
	if challenge.Body != `{"x402Version":2,"accepts":[]}` {
		t.Errorf("Body = %q", challenge.Body)
	}
}

func TestParseReturnsNilWhenNoPaymentInfo(t *testing.T) {
	header := http.Header{}
	body := []byte("plain error")

	challenge := Parse(header, body)
	if challenge != nil {
		t.Fatalf("expected nil, got %+v", challenge)
	}
}

func TestParseHeaderOnly(t *testing.T) {
	header := http.Header{"Payment-Required": []string{"header-value"}}
	body := []byte{}

	challenge := Parse(header, body)
	if challenge == nil {
		t.Fatal("expected challenge")
	}
	if challenge.Header != "header-value" {
		t.Errorf("Header = %q", challenge.Header)
	}
	if challenge.Body != "" {
		t.Errorf("Body = %q, want empty", challenge.Body)
	}
}

func TestParseBodyOnlyWithX402(t *testing.T) {
	header := http.Header{}
	body := []byte(`{"x402Version":1,"accepts":[]}`)

	challenge := Parse(header, body)
	if challenge == nil {
		t.Fatal("expected challenge")
	}
	if challenge.Header != "" {
		t.Errorf("Header = %q, want empty", challenge.Header)
	}
	if challenge.Body != `{"x402Version":1,"accepts":[]}` {
		t.Errorf("Body = %q", challenge.Body)
	}
}

func TestParseBodyOnlyWithoutX402ReturnsNil(t *testing.T) {
	header := http.Header{}
	body := []byte(`{"error":"payment required"}`)

	challenge := Parse(header, body)
	if challenge != nil {
		t.Fatalf("expected nil for non-x402 body, got %+v", challenge)
	}
}

func TestParseTruncatesLongX402Body(t *testing.T) {
	header := http.Header{}
	longBody := make([]byte, 3000)
	for i := range longBody {
		longBody[i] = 'x'
	}
	// Make it look like x402
	copy(longBody, []byte(`{"x402Version":2,"data":"`))

	challenge := Parse(header, longBody)
	if challenge == nil {
		t.Fatal("expected challenge")
	}
	// 2048 + len("... (truncated)") = 2048 + 15 = 2063
	if len(challenge.Body) > 2063 {
		t.Errorf("Body not truncated: len=%d", len(challenge.Body))
	}
}

func TestParseWithBOM(t *testing.T) {
	header := http.Header{}
	body := append([]byte{0xef, 0xbb, 0xbf}, []byte(`{"x402Version":2,"accepts":[]}`)...)

	challenge := Parse(header, body)
	if challenge == nil {
		t.Fatal("expected challenge with BOM")
	}
	if challenge.Body == "" {
		t.Errorf("Body should not be empty")
	}
}

func TestDescribe(t *testing.T) {
	tests := []struct {
		name      string
		challenge *Challenge
		want      string
	}{
		{
			name:      "nil challenge",
			challenge: nil,
			want:      "",
		},
		{
			name:      "header only",
			challenge: &Challenge{Header: "base64value"},
			want:      "Payment-Required header present (base64-encoded x402 challenge)",
		},
		{
			name:      "body only",
			challenge: &Challenge{Body: "body content"},
			want:      "Payment details in response body",
		},
		{
			name:      "both empty",
			challenge: &Challenge{},
			want:      "Payment required (HTTP 402)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.challenge.Describe(); got != tc.want {
				t.Errorf("Describe() = %q, want %q", got, tc.want)
			}
		})
	}
}
