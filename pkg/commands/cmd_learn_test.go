package commands

import (
	"context"
	"strings"
	"testing"
)

func TestLearnCommand_TriggersEvolutionWithFocus(t *testing.T) {
	var gotFocus string
	rt := &Runtime{
		TriggerEvolution: func(focus string) error {
			gotFocus = focus
			return nil
		},
	}
	ex := NewExecutor(NewRegistry(BuiltinDefinitions()), rt)

	var reply string
	result := ex.Execute(context.Background(), Request{
		Text: "/learn fix the release script when the tag is missing",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if result.Outcome != OutcomeHandled {
		t.Fatalf("outcome = %v, want handled", result.Outcome)
	}
	if gotFocus != "fix the release script when the tag is missing" {
		t.Fatalf("focus = %q", gotFocus)
	}
	if !strings.Contains(reply, "Evolution review requested with focus") {
		t.Fatalf("reply = %q", reply)
	}
}

func TestLearnCommand_WithoutFocus(t *testing.T) {
	called := false
	rt := &Runtime{
		TriggerEvolution: func(focus string) error {
			called = true
			if focus != "" {
				t.Fatalf("focus = %q, want empty", focus)
			}
			return nil
		},
	}
	ex := NewExecutor(NewRegistry(BuiltinDefinitions()), rt)

	var reply string
	ex.Execute(context.Background(), Request{
		Text: "/learn",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if !called {
		t.Fatal("TriggerEvolution was not called")
	}
	if reply != "Evolution review requested." {
		t.Fatalf("reply = %q", reply)
	}
}

func TestLearnCommand_UnavailableWithoutRuntime(t *testing.T) {
	ex := NewExecutor(NewRegistry(BuiltinDefinitions()), &Runtime{})
	var reply string
	ex.Execute(context.Background(), Request{
		Text: "/learn",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if reply != unavailableMsg {
		t.Fatalf("reply = %q, want %q", reply, unavailableMsg)
	}
}
