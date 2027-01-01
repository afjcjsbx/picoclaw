package handoff

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCleanTextRejectsSpoofingCharacters(t *testing.T) {
	for name, raw := range map[string]string{
		"right-to-left override": "Pay \u202eEUR 1.00",
		"bidi isolate":           "Example \u2066Bank",
		"zero-width space":       "Exam\u200bple",
		"byte order mark":        "\ufeffExample",
		"C1 control":             "Example\u0085Bank",
		"NUL":                    "Example\x00Bank",
		"too long":               strings.Repeat("a", 121),
		"blank":                  "  \t ",
	} {
		if got, ok := cleanText(raw, 120); ok {
			t.Errorf("%s: accepted %q", name, got)
		}
	}
	// Joiners are part of Persian, Indic and emoji text.
	for _, raw := range []string{
		"\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", "\U0001F469\u200d\U0001F4BB Cafe", "  Example   Cinema  ",
	} {
		if _, ok := cleanText(raw, 100); !ok {
			t.Errorf("rejected legitimate text %q", raw)
		}
	}
	if got, _ := cleanText("  Example \n  Cinema  ", 100); got != "Example Cinema" {
		t.Errorf("cleanText collapsed to %q", got)
	}
}

func TestNormalizeFields(t *testing.T) {
	base := StartOptions{
		Kind:     "Payment",
		Service:  " Example  Cinema ",
		Summary:  "Pay",
		Amount:   "17.00",
		Currency: "eur",
	}
	got, err := base.NormalizeFields()
	if err != nil {
		t.Fatalf("NormalizeFields() error = %v", err)
	}
	if got.Kind != KindPayment || got.Service != "Example Cinema" || got.Currency != "EUR" || got.Instructions != "" {
		t.Fatalf("normalized = %+v", got)
	}

	for name, tc := range map[string]struct {
		mutate  func(*StartOptions)
		wantSub string
	}{
		"bad kind":                {func(o *StartOptions) { o.Kind = "bogus" }, "kind"},
		"blank service":           {func(o *StartOptions) { o.Service = " " }, "service"},
		"bidi summary":            {func(o *StartOptions) { o.Summary = "Pay \u202e1.00" }, "summary"},
		"long instructions":       {func(o *StartOptions) { o.Instructions = strings.Repeat("x", 321) }, "instructions"},
		"amount without currency": {func(o *StartOptions) { o.Currency = "" }, "together"},
		"bad amount":              {func(o *StartOptions) { o.Amount = "17,0000" }, "amount"},
		"bad currency":            {func(o *StartOptions) { o.Currency = "EURO" }, "currency"},
		"payment without amount":  {func(o *StartOptions) { o.Amount, o.Currency = "", "" }, "payment"},
	} {
		opts := base
		tc.mutate(&opts)
		if _, err := opts.NormalizeFields(); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: error = %v, want substring %q", name, err, tc.wantSub)
		}
	}
	if _, err := (StartOptions{Service: "S", Summary: "S"}).NormalizeFields(); err != nil {
		t.Errorf("empty kind should default to other: %v", err)
	}
}

// The tool normalizes first, but Start is the trust boundary: another caller of
// the package must not be able to put spoofed text on the page.
func TestStartEnforcesFieldRules(t *testing.T) {
	launcher := &fakeLauncher{}
	svc := NewService(WithLauncher(launcher))
	defer svc.CloseAll()
	_, err := svc.Start(context.Background(), StartOptions{
		Token: testToken(97), Kind: KindOther, Service: "Exam\u200bple", Summary: "S",
		TargetURL: "https://shop.example.test/checkout", AllowedHosts: []string{"shop.example.test"},
		BaseURL: "http://localhost:18790", Timeout: time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "service") {
		t.Fatalf("Start() error = %v, want the service text rejected", err)
	}
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	if launcher.calls != 0 {
		t.Fatalf("a browser was launched for invalid fields (%d calls)", launcher.calls)
	}
}
