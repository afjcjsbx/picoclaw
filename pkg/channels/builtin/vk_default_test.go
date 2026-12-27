//go:build !custom_channels || !channel_vk

package builtin_test

import "testing"

func TestVKFactoryNotRegisteredUnlessSelected(t *testing.T) {
	assertVKFactoryRegistration(t, false)
}
