package agent

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// DefaultDedupWindow is the duplicate-detection window used when
// FINANCE_AGENT_DEDUP_WINDOW_MINUTES is not set.
const DefaultDedupWindow = 10 * time.Minute

// FlagDuplicates marks, in place, the transactions that repeat an earlier one:
// the same amount, currency and normalized counterparty within window. The
// earliest transaction of a match group is the original; every later one in the
// window gets its ID in DuplicateOf. Both rows are kept.
//
// The date order decides which row is the original, so the caller's slice order
// is not changed. Rows that are not money movements (direction none or unknown)
// are never flagged, and a non-positive window disables the detection.
func FlagDuplicates(txs []Transaction, window time.Duration) {
	if window <= 0 {
		return
	}

	// order holds the indices of the money movements, earliest first, so the
	// original is decided by the email date and not by the input order.
	order := make([]int, 0, len(txs))
	for i := range txs {
		if !isMoneyMovement(txs[i].Direction) {
			continue
		}
		order = append(order, i)
	}
	sort.SliceStable(order, func(a, b int) bool {
		left, right := txs[order[a]], txs[order[b]]
		if !left.EmailDate.Equal(right.EmailDate) {
			return left.EmailDate.Before(right.EmailDate)
		}
		return left.ID < right.ID
	})

	// originals maps a duplicate key to the indices of the chain originals seen
	// so far, in date order. A chain original is a transaction that no earlier
	// one repeated; duplicates are looked up against them only, so every
	// duplicate points at the first transaction of its window.
	originals := make(map[string][]int, len(order))
	for _, i := range order {
		tx := &txs[i]
		key := duplicateKey(*tx)
		duplicateOf := ""
		for _, original := range originals[key] {
			if tx.EmailDate.Sub(txs[original].EmailDate) <= window {
				duplicateOf = txs[original].ID
				break
			}
		}
		if duplicateOf != "" {
			tx.DuplicateOf = duplicateOf
			continue
		}
		originals[key] = append(originals[key], i)
	}
}

// isMoneyMovement reports whether a direction carries the user's money.
func isMoneyMovement(direction string) bool {
	switch normalizeDirection(direction) {
	case DirectionIncome, DirectionExpense:
		return true
	}
	return false
}

// duplicateKey groups transactions that can repeat each other: the amount, the
// currency and the normalized counterparty.
func duplicateKey(tx Transaction) string {
	return fmt.Sprintf("%d|%s|%s", tx.AmountCents, reportCurrency(tx.Currency), normalizeCounterparty(tx.Counterparty))
}

// normalizeCounterparty folds accents, lower-cases and collapses whitespace, so
// "  Diego Muñoz " and "diego munoz" compare equal.
func normalizeCounterparty(counterparty string) string {
	return strings.Join(strings.Fields(foldASCII(strings.ToLower(counterparty))), " ")
}
