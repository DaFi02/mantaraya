// Package formats loads the parametric transaction-format registry
// (formats.json) and extracts transactions from an email deterministically.
//
// The registry is data, not code: adding a bank or payment channel is a new
// JSON entry, and only emails no entry matches reach the LLM fallback. Every
// entry carries a "comment" that documents the wording it reads.
package formats

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"

	"finance-agent/internal/store"
)

// DefaultPath is where the registry is read from, relative to the working
// directory. The file ships with the repository and is required by analyze.
const DefaultPath = "./formats.json"

// Confidence is the certainty reported for a deterministic match: the registry
// read the amount and counterparty itself, so no model judgment is involved.
const Confidence = 0.98

// Direction kinds a format entry can declare.
const (
	KindExpense = "expense"
	KindIncome  = "income"
)

// DefaultCurrency is used when a match carries no currency symbol and the
// format declares none.
const DefaultCurrency = "PEN"

// Registry is the loaded formats.json: the own-account markers used to detect
// internal transfers plus the compiled format entries in match order.
type Registry struct {
	// OwnAccountMarkers are lower-cased body substrings that identify a
	// movement between the user's own accounts.
	OwnAccountMarkers []string
	// Formats are tried in file order; the first match wins.
	Formats []Format
}

// Format is one compiled registry entry.
type Format struct {
	// ID identifies the format in the transaction and the report.
	ID string
	// Comment documents the wording the entry reads.
	Comment string
	// Sender is the pattern matched against the From header.
	Sender string
	// Kind is KindExpense or KindIncome.
	Kind string
	// Amount is the pattern whose first capture group holds the amount.
	Amount string
	// Counterparty is the pattern whose first capture group holds the other
	// party; empty when the format has no counterparty.
	Counterparty string
	// Direction is an optional body pattern that must also match, used to
	// distinguish one destination or wording from another.
	Direction string
	// CurrencyDefault applies when the match carries no currency symbol.
	CurrencyDefault string

	sender       *regexp.Regexp
	amount       *regexp.Regexp
	counterparty *regexp.Regexp
	direction    *regexp.Regexp
}

// formatEntry is the JSON shape of one registry entry.
type formatEntry struct {
	ID              string `json:"id"`
	Comment         string `json:"comment"`
	Sender          string `json:"sender"`
	Kind            string `json:"kind"`
	Amount          string `json:"amount"`
	Counterparty    string `json:"counterparty"`
	Direction       string `json:"direction"`
	CurrencyDefault string `json:"currency_default"`
}

// ExtractedTx is the transaction a registry entry reads from one email.
type ExtractedTx struct {
	// Direction is KindExpense or KindIncome, as the format declares.
	Direction string
	// AmountCents is the amount in minor units.
	AmountCents int64
	// Currency is the ISO code, defaulted to the format's currency.
	Currency string
	// Counterparty is the other party, empty when the format has none.
	Counterparty string
	// FormatID is the registry entry that matched.
	FormatID string
	// Confidence is Confidence for every deterministic match.
	Confidence float64
}

// Load reads and compiles the registry at path. A missing or malformed file is
// an error that names path: the registry is required, and silently running
// without it would turn every email into an LLM call.
func Load(path string) (Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Registry{}, fmt.Errorf("read format registry %s: %w", path, err)
	}

	var file struct {
		OwnAccountMarkers []string      `json:"own_account_markers"`
		Formats           []formatEntry `json:"formats"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return Registry{}, fmt.Errorf("decode format registry %s: %w", path, err)
	}

	reg := Registry{OwnAccountMarkers: normalizeMarkers(file.OwnAccountMarkers)}
	for i, entry := range file.Formats {
		format, err := compile(entry)
		if err != nil {
			return Registry{}, fmt.Errorf("load format registry %s: entry %d: %w", path, i+1, err)
		}
		reg.Formats = append(reg.Formats, format)
	}
	return reg, nil
}

// compile validates one entry and compiles its patterns.
func compile(entry formatEntry) (Format, error) {
	id := strings.TrimSpace(entry.ID)
	if id == "" {
		return Format{}, fmt.Errorf("missing id")
	}
	kind := strings.ToLower(strings.TrimSpace(entry.Kind))
	if kind != KindExpense && kind != KindIncome {
		return Format{}, fmt.Errorf("format %q: kind %q, want %q or %q", id, entry.Kind, KindExpense, KindIncome)
	}
	if strings.TrimSpace(entry.Sender) == "" {
		return Format{}, fmt.Errorf("format %q: missing sender pattern", id)
	}
	if strings.TrimSpace(entry.Amount) == "" {
		return Format{}, fmt.Errorf("format %q: missing amount pattern", id)
	}

	format := Format{
		ID:              id,
		Comment:         strings.TrimSpace(entry.Comment),
		Sender:          entry.Sender,
		Kind:            kind,
		Amount:          entry.Amount,
		Counterparty:    entry.Counterparty,
		Direction:       entry.Direction,
		CurrencyDefault: strings.ToUpper(strings.TrimSpace(entry.CurrencyDefault)),
	}
	if format.CurrencyDefault == "" {
		format.CurrencyDefault = DefaultCurrency
	}

	var err error
	if format.sender, err = compilePattern(entry.Sender); err != nil {
		return Format{}, fmt.Errorf("format %q: sender: %w", id, err)
	}
	if format.amount, err = compilePattern(entry.Amount); err != nil {
		return Format{}, fmt.Errorf("format %q: amount: %w", id, err)
	}
	if format.amount.NumSubexp() < 1 {
		return Format{}, fmt.Errorf("format %q: amount pattern needs one capture group for the amount", id)
	}
	if strings.TrimSpace(entry.Counterparty) != "" {
		if format.counterparty, err = compilePattern(entry.Counterparty); err != nil {
			return Format{}, fmt.Errorf("format %q: counterparty: %w", id, err)
		}
		if format.counterparty.NumSubexp() < 1 {
			return Format{}, fmt.Errorf("format %q: counterparty pattern needs one capture group for the name", id)
		}
	}
	if strings.TrimSpace(entry.Direction) != "" {
		if format.direction, err = compilePattern(entry.Direction); err != nil {
			return Format{}, fmt.Errorf("format %q: direction: %w", id, err)
		}
	}
	return format, nil
}

// compilePattern compiles pattern case-insensitively.
func compilePattern(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile("(?i)" + pattern)
}

// Extract reads msg with the registry, trying the formats in file order and
// returning the first one that matches. A format matches when its sender
// pattern matches From, its direction pattern (when present) matches the body,
// its amount pattern matches the body, and its counterparty pattern (when
// present) also matches the body; the body is the only text searched.
func Extract(msg store.Message, reg Registry) (ExtractedTx, bool) {
	for _, format := range reg.Formats {
		if !format.sender.MatchString(msg.From) {
			continue
		}
		if format.direction != nil && !format.direction.MatchString(msg.BodyText) {
			continue
		}
		amount := format.amount.FindStringSubmatch(msg.BodyText)
		if amount == nil {
			continue
		}
		cents, ok := parseAmountCents(amount[1])
		if !ok {
			continue
		}

		counterparty := ""
		if format.counterparty != nil {
			name := format.counterparty.FindStringSubmatch(msg.BodyText)
			if name == nil {
				continue
			}
			counterparty = strings.TrimSpace(name[1])
		}

		return ExtractedTx{
			Direction:    format.Kind,
			AmountCents:  cents,
			Currency:     currencyOf(amount[0], format.CurrencyDefault),
			Counterparty: counterparty,
			FormatID:     format.ID,
			Confidence:   Confidence,
		}, true
	}
	return ExtractedTx{}, false
}

// parseAmountCents turns a matched decimal string into minor units, dropping
// the thousands separators real statements use ("1,234.56").
func parseAmountCents(raw string) (int64, bool) {
	value, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(raw), ",", ""), 64)
	if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return int64(math.Round(value * 100)), true
}

// currencyOf reads the currency from the matched amount text, falling back to
// the format's default. US$ and USD select USD; S/ and PEN select PEN.
func currencyOf(matchText, fallback string) string {
	lower := strings.ToLower(matchText)
	switch {
	case strings.Contains(lower, "us$"), strings.Contains(lower, "usd"):
		return "USD"
	case strings.Contains(lower, "s/"), strings.Contains(lower, "pen"):
		return "PEN"
	}
	if fallback == "" {
		return DefaultCurrency
	}
	return fallback
}

// normalizeMarkers trims and lower-cases the own-account markers and drops the
// blank ones, so a stray entry cannot match every body.
func normalizeMarkers(markers []string) []string {
	out := make([]string, 0, len(markers))
	for _, marker := range markers {
		marker = strings.ToLower(strings.TrimSpace(marker))
		if marker == "" {
			continue
		}
		out = append(out, marker)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
