//go:build !custom_channels

package builtin_test

import "testing"

func TestMailFactoryRegisteredByDefault(t *testing.T) {
	assertMailFactoryRegistration(t, true)
}
