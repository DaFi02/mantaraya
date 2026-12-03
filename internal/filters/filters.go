// Package filters loads the optional sender filter file that makes fetch and
// analyze faster and more precise by dropping or forcing whole senders before
// the keyword heuristic runs.
package filters

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// DefaultPath is where the optional filter file is read from, relative to the
// working directory.
const DefaultPath = "./filters.json"

// Decisions returned by Decision, in precedence order for a single sender:
// exclude wins over include, and an unmatched sender falls back to the
// keyword heuristic.
const (
	DecisionExclude   = "exclude"
	DecisionInclude   = "include"
	DecisionHeuristic = "heuristic"
)

// Filters holds the sender substrings to exclude or include. Its zero value
// keeps the keyword heuristic on every sender, which is what happens when no
// filters.json exists.
type Filters struct {
	// ExcludeSenders are substrings of From headers whose emails are dropped.
	ExcludeSenders []string `json:"exclude_senders"`
	// IncludeSenders are substrings of From headers whose emails are forced
	// past the keyword heuristic.
	IncludeSenders []string `json:"include_senders"`
}

// Load reads path. A missing file is not an error: it yields the zero Filters,
// so the feature stays optional and the first fetch works without setup.
// Entries are trimmed and lower-cased, and blank entries are dropped so an
// empty substring cannot match every sender.
func Load(path string) (Filters, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Filters{}, nil
	}
	if err != nil {
		return Filters{}, fmt.Errorf("read %s: %w", path, err)
	}

	var f Filters
	if err := json.Unmarshal(data, &f); err != nil {
		return Filters{}, fmt.Errorf("decode %s: %w", path, err)
	}
	f.ExcludeSenders = normalizeEntries(f.ExcludeSenders)
	f.IncludeSenders = normalizeEntries(f.IncludeSenders)
	return f, nil
}

// normalizeEntries trims and lower-cases every entry, dropping the blank ones.
func normalizeEntries(entries []string) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Match reports whether from matches any exclude or include entry. The match
// is case-insensitive and a plain substring of the raw From header, so
// "yape.pe" matches both "notificaciones@yape.pe" and "Yape <no-reply@yape.pe>".
func (f Filters) Match(from string) bool {
	return matchesAny(f.ExcludeSenders, from) || matchesAny(f.IncludeSenders, from)
}

// Decision returns the filter rule that applies to from: exclude wins over
// include when both match, and an unmatched sender falls back to the keyword
// heuristic. Entries are already normalized, so from is compared as given.
func Decision(f Filters, from string) string {
	if matchesAny(f.ExcludeSenders, from) {
		return DecisionExclude
	}
	if matchesAny(f.IncludeSenders, from) {
		return DecisionInclude
	}
	return DecisionHeuristic
}

// matchesAny reports whether the lower-cased from contains one of entries.
func matchesAny(entries []string, from string) bool {
	from = strings.ToLower(from)
	for _, entry := range entries {
		if strings.Contains(from, entry) {
			return true
		}
	}
	return false
}
