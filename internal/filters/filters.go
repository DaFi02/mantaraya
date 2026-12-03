// Package filters loads the optional file that makes fetch and analyze faster
// and more precise by dropping or forcing whole senders before the keyword
// heuristic runs, and that names the user's own names for internal-transfer
// detection.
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

// defaultMyIdentifiers are the own-name markers used to detect internal
// transfers when filters.json is missing or omits "my_identifiers".
var defaultMyIdentifiers = []string{"andia"}

// Filters holds the sender substrings to exclude or include and the user's own
// name markers. With no filters.json the sender lists stay empty, which keeps
// the keyword heuristic on every sender, and Load fills the default own-name
// markers.
type Filters struct {
	// ExcludeSenders are substrings of From headers whose emails are dropped.
	ExcludeSenders []string `json:"exclude_senders"`
	// IncludeSenders are substrings of From headers whose emails are forced
	// past the keyword heuristic.
	IncludeSenders []string `json:"include_senders"`
	// MyIdentifiers are substrings of the user's own names: a movement whose
	// counterparty or email subject contains one of them is an internal
	// transfer between own accounts. They default to defaultMyIdentifiers when
	// the file or the field is missing; an explicit empty list disables the
	// detection.
	MyIdentifiers []string `json:"my_identifiers"`
}

// Load reads path. A missing file is not an error: it yields the zero Filters
// plus the default own-name markers, so the feature stays optional and the first
// fetch works without setup. Entries are trimmed and lower-cased, and blank
// entries are dropped so an empty substring cannot match every sender.
func Load(path string) (Filters, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return withDefaults(Filters{}), nil
	}
	if err != nil {
		return Filters{}, fmt.Errorf("read %s: %w", path, err)
	}

	// A pointer field distinguishes an absent "my_identifiers" from an explicit
	// empty list.
	var file struct {
		ExcludeSenders []string  `json:"exclude_senders"`
		IncludeSenders []string  `json:"include_senders"`
		MyIdentifiers  *[]string `json:"my_identifiers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return Filters{}, fmt.Errorf("decode %s: %w", path, err)
	}

	f := Filters{ExcludeSenders: file.ExcludeSenders, IncludeSenders: file.IncludeSenders}
	if file.MyIdentifiers != nil {
		f.MyIdentifiers = *file.MyIdentifiers
	} else {
		f.MyIdentifiers = append([]string(nil), defaultMyIdentifiers...)
	}

	f.ExcludeSenders = normalizeEntries(f.ExcludeSenders)
	f.IncludeSenders = normalizeEntries(f.IncludeSenders)
	f.MyIdentifiers = normalizeEntries(f.MyIdentifiers)
	return f, nil
}

// withDefaults fills the filters that have a documented default.
func withDefaults(f Filters) Filters {
	f.MyIdentifiers = append([]string(nil), defaultMyIdentifiers...)
	return f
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
