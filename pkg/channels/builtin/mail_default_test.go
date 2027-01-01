//go:build !custom_channels

package builtin_test

import "testing"

func TestMailFactoryNotRegisteredByDefault(t *testing.T) {
	assertMailFactoryRegistration(t, false)
}
