package agent

import (
	"testing"

	"finance-agent/internal/store"
)

// transferFixture is one message per detection path plus one unrelated
// movement.
func transferFixture() ([]store.Message, []Transaction) {
	messages := []store.Message{
		{
			ID:       "m1",
			Subject:  "Constancia de Pago Plin",
			BodyText: "Destinatario\nJAVIER ROBERTO ANDIA\nDestino\nPlin\nMonto y moneda\nS/ 50.00",
		},
		{
			ID:       "m2",
			Subject:  "Yapeaste a Maria",
			BodyText: "Yapeaste S/ 20.00 a Maria Torres",
		},
		{
			ID:       "m3",
			Subject:  "Pago de servicio",
			BodyText: "Pagaste S/ 30.00 a Luz del Sur",
		},
		{
			ID:       "m4",
			Subject:  "Transferencia entre cuentas",
			BodyText: "Transferencia a tu Cuenta Simple Propia 898 3447611858",
		},
	}
	txs := []Transaction{
		{ID: "tx-1", EmailID: "m1", EmailSubject: "Constancia de Pago Plin", Counterparty: "JAVIER ROBERTO ANDIA", Direction: DirectionExpense},
		{ID: "tx-2", EmailID: "m2", EmailSubject: "Yapeaste a Maria", Counterparty: "Maria Torres", Direction: DirectionExpense},
		{ID: "tx-3", EmailID: "m3", EmailSubject: "Pago de servicio", Counterparty: "Luz del Sur", Direction: DirectionExpense},
		{ID: "tx-4", EmailID: "m4", EmailSubject: "Transferencia entre cuentas", Counterparty: "Cuenta Simple Propia", Direction: DirectionExpense},
	}
	return messages, txs
}

// TestMarkInternalTransfersByIdentifier covers the own-name rule: a movement
// whose counterparty names the user is between own accounts.
func TestMarkInternalTransfersByIdentifier(t *testing.T) {
	messages, txs := transferFixture()

	MarkInternalTransfers(txs, messages, []string{"andia"}, nil)

	want := map[string]bool{"tx-1": true, "tx-2": false, "tx-3": false, "tx-4": false}
	for _, tx := range txs {
		if tx.InternalTransfer != want[tx.ID] {
			t.Fatalf("transaction %s InternalTransfer = %v, want %v", tx.ID, tx.InternalTransfer, want[tx.ID])
		}
	}
}

// TestMarkInternalTransfersBySubject covers the subject rule: the identifier
// can appear in the email subject rather than the counterparty.
func TestMarkInternalTransfersBySubject(t *testing.T) {
	messages := []store.Message{{ID: "m1", Subject: "Pago a ANDIA por servicio", BodyText: "sin datos"}}
	txs := []Transaction{{ID: "tx-1", EmailID: "m1", EmailSubject: "Pago a ANDIA por servicio", Counterparty: "Tercero"}}

	MarkInternalTransfers(txs, messages, []string{"andia"}, nil)

	if !txs[0].InternalTransfer {
		t.Fatal("InternalTransfer = false, want true for an identifier in the subject")
	}
}

// TestMarkInternalTransfersFoldsAccents covers the comparison: identifiers and
// subjects match case-insensitively and accent-insensitively.
func TestMarkInternalTransfersFoldsAccents(t *testing.T) {
	messages := []store.Message{{ID: "m1", Subject: "Pago", BodyText: "sin datos"}}
	txs := []Transaction{{ID: "tx-1", EmailID: "m1", EmailSubject: "Pago", Counterparty: "DIEGO MUNOZ"}}

	MarkInternalTransfers(txs, messages, []string{"Muñoz"}, nil)

	if !txs[0].InternalTransfer {
		t.Fatal("InternalTransfer = false, want true for an accent-folded identifier")
	}
}

// TestMarkInternalTransfersByOwnAccountMarker covers the formats.json rule: an
// own-account marker anywhere in the body marks the movement internal.
func TestMarkInternalTransfersByOwnAccountMarker(t *testing.T) {
	messages, txs := transferFixture()

	MarkInternalTransfers(txs, messages, nil, []string{"cuenta simple propia"})

	want := map[string]bool{"tx-1": false, "tx-2": false, "tx-3": false, "tx-4": true}
	for _, tx := range txs {
		if tx.InternalTransfer != want[tx.ID] {
			t.Fatalf("transaction %s InternalTransfer = %v, want %v", tx.ID, tx.InternalTransfer, want[tx.ID])
		}
	}
}

// TestMarkInternalTransfersWithoutRules covers the empty configuration: with no
// identifier and no marker nothing is flagged.
func TestMarkInternalTransfersWithoutRules(t *testing.T) {
	messages, txs := transferFixture()

	MarkInternalTransfers(txs, messages, nil, nil)

	for _, tx := range txs {
		if tx.InternalTransfer {
			t.Fatalf("transaction %s InternalTransfer = true, want false without rules", tx.ID)
		}
	}
}
