//go:build custom_channels && !channel_mail

package builtin_test

import "testing"

func TestMailFactoryNotRegisteredWhenNotSelected(t *testing.T) {
	assertMailFactoryRegistration(t, false)
}
