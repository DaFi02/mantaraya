// Package agent decides which stored emails are banking or payment
// notifications and extracts structured transactions from them with an
// OpenAI-compatible LLM.
package agent

import (
	"strings"

	"finance-agent/internal/store"
)

// financialKeywords are matched as substrings of a message's From address or
// Subject, after lower-casing and ASCII folding.
//
// The heuristic deliberately favours recall over precision: it is better to
// hand a few irrelevant emails to the LLM than to drop a real Yape/Plin/bank
// notification. The agent classifies every email it receives and discards the
// ones it cannot read as a transaction, so a false positive costs one cheap
// LLM call, while a false negative silently loses a transaction from the
// report. Keep this list broad; add narrow business rules to the agent, not
// here.
var financialKeywords = []string{
	"yape",
	"plin",
	"bbva",
	"bcp",
	"interbank",
	"scotiabank",
	"payet",
	"ripley",
	"banco",
	"pago",
	"transferencia",
	"comprobante",
	"movimiento",
	"extracto",
	"recibo",
	"debit",
	"credito",
}

// TopUpCriteriaFunc decides whether a message is a financial notification.
// Callers and tests can inject their own criteria instead of IsFinancial.
type TopUpCriteriaFunc func(msg store.Message) bool

// DefaultTopUpCriteria is the built-in heuristic used unless a caller passes
// its own TopUpCriteriaFunc.
var DefaultTopUpCriteria TopUpCriteriaFunc = IsFinancial

// IsFinancial reports whether msg looks like a banking or payment notification
// (Yape, Plin, Peruvian banks). It is a pure, conservative-in-the-other-
// direction keyword match on the From address and the Subject.
func IsFinancial(msg store.Message) bool {
	haystack := normalize(msg.From) + "\n" + normalize(msg.Subject)
	for _, keyword := range financialKeywords {
		if strings.Contains(haystack, keyword) {
			return true
		}
	}
	return false
}

// normalize lower-cases s and folds common Spanish accents to ASCII so that
// "Débito" and "debito" match the same keyword.
func normalize(s string) string {
	return foldASCII(strings.ToLower(s))
}

// foldASCII replaces accented Latin letters with their ASCII base letter and
// leaves every other rune untouched.
func foldASCII(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case 'á', 'à', 'ä', 'â', 'ã':
			return 'a'
		case 'é', 'è', 'ë', 'ê':
			return 'e'
		case 'í', 'ì', 'ï', 'î':
			return 'i'
		case 'ó', 'ò', 'ö', 'ô', 'õ':
			return 'o'
		case 'ú', 'ù', 'ü', 'û':
			return 'u'
		case 'ñ':
			return 'n'
		case 'ç':
			return 'c'
		}
		return r
	}, s)
}
