package agent

import (
	"strings"

	"finance-agent/internal/store"
)

// MarkInternalTransfers sets InternalTransfer on the transactions that moved
// money between the user's own accounts.
//
// A transaction is internal when its counterparty or the subject of its email
// contains one of identifiers (the my_identifiers of filters.json), or when the
// body of its email contains one of ownAccountMarkers (the own_account_markers
// of formats.json). The comparison is case-insensitive and accent-folded.
//
// The body lives in the stored message rather than in the Transaction, so the
// messages that produced txs are passed in and matched by EmailID.
func MarkInternalTransfers(txs []Transaction, messages []store.Message, identifiers, ownAccountMarkers []string) {
	bodies := make(map[string]string, len(messages))
	for _, msg := range messages {
		bodies[msg.ID] = msg.BodyText
	}
	ownIdentifiers := foldAll(identifiers)
	markers := foldAll(ownAccountMarkers)

	for i := range txs {
		tx := &txs[i]
		if containsFolded(tx.Counterparty, ownIdentifiers) ||
			containsFolded(tx.EmailSubject, ownIdentifiers) ||
			containsFolded(bodies[tx.EmailID], markers) {
			tx.InternalTransfer = true
		}
	}
}

// foldAll lower-cases, folds accents and trims every entry, dropping the blanks.
func foldAll(entries []string) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(foldASCII(strings.ToLower(entry)))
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

// containsFolded reports whether haystack contains any of the folded needles,
// comparing with the same folding and lower-casing.
func containsFolded(haystack string, needles []string) bool {
	if len(needles) == 0 {
		return false
	}
	haystack = foldASCII(strings.ToLower(haystack))
	for _, needle := range needles {
		if strings.Contains(haystack, needle) {
			return true
		}
	}
	return false
}
