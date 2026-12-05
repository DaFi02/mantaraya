package db

import (
	"context"
	"fmt"
	"os"

	"finance-agent/internal/agent"
)

// ImportCSV reads a transactions CSV written by an earlier file-mode analyze
// run and upserts every row by its ID, so running it again changes nothing.
// It returns how many rows the file carried.
//
// The boot path calls it once, when the database has no transaction yet and the
// legacy data/transactions.csv exists; after that the CSV is only an export.
func ImportCSV(ctx context.Context, store *Store, csvPath string) (int, error) {
	f, err := os.Open(csvPath)
	if err != nil {
		return 0, fmt.Errorf("db: import %s: %w", csvPath, err)
	}
	defer f.Close()

	txs, err := agent.ReadCSV(f)
	if err != nil {
		return 0, fmt.Errorf("db: import %s: %w", csvPath, err)
	}
	if err := store.UpsertTransactions(ctx, txs); err != nil {
		return 0, fmt.Errorf("db: import %s: %w", csvPath, err)
	}
	return len(txs), nil
}
