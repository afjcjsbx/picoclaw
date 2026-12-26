package handoff

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on the model-supplied text shown on the handoff page.
const (
	MaxServiceRunes      = 120
	MaxSummaryRunes      = 500
	MaxInstructionsRunes = 320
	maxAmountRunes       = 32
)

var (
	// Up to three decimals: KWD, BHD, OMR, JOD and TND are minor-unit 1/1000.
	amountPattern   = regexp.MustCompile(`^[0-9]{1,9}([.,][0-9]{1,3})?$`)
	currencyPattern = regexp.MustCompile(`^[A-Za-z]{3}$`)
)

// NormalizeFields validates the human-facing fields of a handoff (kind, service,
// summary, instructions, amount, currency) and returns a copy with them
// normalized: kind lower-cased, text collapsed to single-spaced lines, currency
// upper-cased. The fields come from the model and are rendered on a page the
// user trusts, so Start applies it to every caller; the MCP tool calls it first
// to report errors and to echo the normalized values.
func (o StartOptions) NormalizeFields() (StartOptions, error) {
	kind, err := NormalizeHandoffKind(o.Kind)
	if err != nil {
		return o, err
	}
	service, ok := cleanText(o.Service, MaxServiceRunes)
	if !ok {
		return o, fmt.Errorf("service must be a non-empty single-line string of at most %d characters", MaxServiceRunes)
	}
	summary, ok := cleanText(o.Summary, MaxSummaryRunes)
	if !ok {
		return o, fmt.Errorf("summary must be a non-empty single-line string of at most %d characters", MaxSummaryRunes)
	}
	instructions := ""
	if strings.TrimSpace(o.Instructions) != "" {
		if instructions, ok = cleanText(o.Instructions, MaxInstructionsRunes); !ok {
			return o, fmt.Errorf(
				"instructions must be a single-line string of at most %d characters",
				MaxInstructionsRunes,
			)
		}
	}
	amount := strings.TrimSpace(o.Amount)
	currency := strings.ToUpper(strings.TrimSpace(o.Currency))
	if (amount == "") != (currency == "") {
		return o, errors.New("amount and currency must be provided together")
	}
	if amount != "" {
		if len(amount) > maxAmountRunes || !amountPattern.MatchString(amount) {
			return o, errors.New(`amount must be a simple decimal value such as "17.00"`)
		}
		if !currencyPattern.MatchString(currency) {
			return o, errors.New("currency must be a three-letter ISO code such as EUR")
		}
	}
	if kind == KindPayment && amount == "" {
		return o, errors.New("payment handoffs require amount and currency")
	}
	o.Kind, o.Service, o.Summary, o.Instructions, o.Amount, o.Currency =
		kind, service, summary, instructions, amount, currency
	return o, nil
}

func cleanText(raw string, maxRunes int) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	for _, r := range s {
		if r == utf8.RuneError || r == unicode.ReplacementChar {
			continue
		}
		if (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') || isInvisibleFormatRune(r) {
			return "", false
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || utf8.RuneCountInString(s) > maxRunes {
		return "", false
	}
	return s, true
}

// isInvisibleFormatRune reports bidi controls and zero-width characters that
// let model-supplied text render as something other than what it contains (for
// example a right-to-left override reordering a merchant name or amount). The
// joiners U+200C/U+200D stay allowed: they are part of Persian, Indic and emoji
// text.
func isInvisibleFormatRune(r rune) bool {
	switch {
	case r == 0x200B, r == 0x200E, r == 0x200F, r == 0x061C, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
