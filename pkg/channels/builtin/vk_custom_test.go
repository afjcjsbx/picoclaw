//go:build custom_channels && channel_vk

package builtin_test

import "testing"

func TestVKFactoryRegisteredWhenSelected(t *testing.T) {
	assertVKFactoryRegistration(t, true)
}
