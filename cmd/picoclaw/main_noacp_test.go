//go:build !acp

package main

import "testing"

func TestACPCommandDisabledByDefault(t *testing.T) {
	for _, command := range NewPicoclawCommand().Commands() {
		if command.Name() == "acp" {
			t.Fatal("acp command is available without the acp build tag")
		}
	}
}
