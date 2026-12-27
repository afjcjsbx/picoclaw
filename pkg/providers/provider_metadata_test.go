package providers

import "testing"

// TestProviderMetadataDerivedFields verifies that init() correctly populates
// fields derived from the map literal: ID matches the map key, DefaultModelAllowed
// is the inverse of NoDefaultModel, and IsCreatableModelProvider ≡ IsSupportedModelProvider.
func TestProviderMetadataDerivedFields(t *testing.T) {
	for key, opt := range modelProviderOptionsByName {
		if opt.ID != key {
			t.Errorf("provider %q: ID = %q, want %q", key, opt.ID, key)
		}
		want := !opt.NoDefaultModel
		if opt.DefaultModelAllowed != want {
			t.Errorf("provider %q: DefaultModelAllowed = %v, want %v (NoDefaultModel=%v)",
				key, opt.DefaultModelAllowed, want, opt.NoDefaultModel)
		}
		if got, want := IsCreatableModelProvider(key), IsSupportedModelProvider(key); got != want {
			t.Errorf("provider %q: IsCreatableModelProvider=%v != IsSupportedModelProvider=%v",
				key, got, want)
		}
	}

	// elevenlabs is the one exception: NoDefaultModel must be true.
	el, ok := modelProviderOptionsByName["elevenlabs"]
	if !ok {
		t.Fatal("elevenlabs entry missing from catalog")
	}
	if !el.NoDefaultModel {
		t.Error("elevenlabs: NoDefaultModel should be true")
	}
	if el.DefaultModelAllowed {
		t.Error("elevenlabs: DefaultModelAllowed should be false")
	}

	// All other providers must have DefaultModelAllowed = true.
	for key, opt := range modelProviderOptionsByName {
		if key == "elevenlabs" {
			continue
		}
		if !opt.DefaultModelAllowed {
			t.Errorf("provider %q: DefaultModelAllowed should be true", key)
		}
	}
}
