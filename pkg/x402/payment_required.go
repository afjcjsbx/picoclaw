// Package x402 detects HTTP 402 Payment Required responses.
//
// PicoClaw does not create or submit payments. This package only signals
// that a resource requires payment so the agent and user are informed.
package x402

import (
	"net/http"
)

// Challenge is a minimal payment challenge indicator.
// It only carries the raw header/body for user display; no parsing is done.
type Challenge struct {
	Header string `json:"header,omitempty"`
	Body   string `json:"body,omitempty"`
}

// Parse checks for a payment challenge in an HTTP 402 response.
// It returns a minimal Challenge with raw header/body, or nil if not a 402.
func Parse(header http.Header, body []byte) *Challenge {
	// Only signal on actual 402 status; the caller checks status first.
	// We capture raw header/body for display, but only if they look like x402.
	challenge := &Challenge{}

	if value := paymentRequiredHeader(header); value != "" {
		challenge.Header = value
	}
	if looksLikeX402(body) {
		// Truncate body to reasonable size for display
		const maxBody = 2048
		if len(body) > maxBody {
			challenge.Body = string(body[:maxBody]) + "... (truncated)"
		} else {
			challenge.Body = string(body)
		}
	}

	// Return nil if nothing useful to show
	if challenge.Header == "" && challenge.Body == "" {
		return nil
	}
	return challenge
}

// looksLikeX402 checks if the body contains x402-specific markers.
func looksLikeX402(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	// Quick check for x402 version field - handle whitespace after {
	const prefix = `{"x402Version":`
	if len(body) < len(prefix) {
		return false
	}
	// Check without BOM - skip whitespace after {
	if body[0] == '{' {
		idx := 1
		// Skip whitespace
		for idx < len(body) && (body[idx] == ' ' || body[idx] == '\t' || body[idx] == '\n' || body[idx] == '\r') {
			idx++
		}
		// Check if the rest matches the prefix (without the leading {)
		if idx+len(prefix)-1 <= len(body) && string(body[idx:idx+len(prefix)-1]) == prefix[1:] {
			return true
		}
	}
	// Check with UTF-8 BOM
	if len(body) > len(prefix)+3 && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf {
		idx := 3
		if body[idx] == '{' {
			idx++
			for idx < len(body) && (body[idx] == ' ' || body[idx] == '\t' || body[idx] == '\n' || body[idx] == '\r') {
				idx++
			}
			if idx+len(prefix)-1 <= len(body) && string(body[idx:idx+len(prefix)-1]) == prefix[1:] {
				return true
			}
		}
	}
	return false
}

// paymentRequiredHeader extracts the Payment-Required header value if present.
func paymentRequiredHeader(header http.Header) string {
	for _, value := range header.Values("Payment-Required") {
		if value != "" {
			return value
		}
	}
	return ""
}

// Describe returns a simple human-readable message.
func (c *Challenge) Describe() string {
	if c == nil {
		return ""
	}
	if c.Header != "" {
		return "Payment-Required header present (base64-encoded x402 challenge)"
	}
	if c.Body != "" {
		return "Payment details in response body"
	}
	return "Payment required (HTTP 402)"
}

