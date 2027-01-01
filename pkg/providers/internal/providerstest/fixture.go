// Package providerstest holds small fixtures shared by provider tests.
package providerstest

import "strings"

// Base64 returns a base64-alphabet string of about n bytes.
func Base64(n int) string { return strings.Repeat("QUJD", n/4) }
