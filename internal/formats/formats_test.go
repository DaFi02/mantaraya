package formats

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"finance-agent/internal/store"
)

// shipped loads the registry that the repository ships at its root, so the
// tests run against the real data and not a copy.
func shipped(t *testing.T) Registry {
	t.Helper()
	reg, err := Load(filepath.Join("..", "..", "formats.json"))
	if err != nil {
		t.Fatalf("Load(shipped formats.json) error = %v, want nil", err)
	}
	return reg
}

// custom compiles one format entry directly, for the cases the shipped
// registry does not cover.
func custom(t *testing.T, entry formatEntry) Registry {
	t.Helper()
	format, err := compile(entry)
	if err != nil {
		t.Fatalf("compile(%#v) error = %v, want nil", entry, err)
	}
	return Registry{Formats: []Format{format}}
}

func message(from, body string) store.Message {
	return store.Message{ID: "m1", From: from, Subject: "notification", BodyText: body}
}

func TestDefaultPath(t *testing.T) {
	if DefaultPath != "./formats.json" {
		t.Fatalf("DefaultPath = %q, want ./formats.json", DefaultPath)
	}
}

// TestLoadMissingFileNamesPath covers the required-file contract: a missing
// registry is an error that names the path, never a silent LLM-only run.
func TestLoadMissingFileNamesPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "formats.json")

	_, err := Load(path)
	if err == nil {
		t.Fatal("Load(missing) error = nil, want an error naming the path")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("error = %q, want it to name %s", err, path)
	}
}

func TestLoadMalformedFileNamesPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "formats.json")
	if err := os.WriteFile(path, []byte(`{"formats": [`), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}

	_, err := Load(path)
	if err == nil {
		t.Fatal("Load(malformed) error = nil, want a decode error")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("error = %q, want it to name %s", err, path)
	}
}

// TestLoadRejectsInvalidEntries covers the registry validation: a broken entry
// never reaches extraction, and the error names the file.
func TestLoadRejectsInvalidEntries(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "missing id",
			body: `{"formats":[{"sender":"yape","kind":"expense","amount":"([\\d]+)"}]}`,
		},
		{
			name: "unknown kind",
			body: `{"formats":[{"id":"x","sender":"yape","kind":"refund","amount":"([\\d]+)"}]}`,
		},
		{
			name: "invalid regex",
			body: `{"formats":[{"id":"x","sender":"yape","kind":"expense","amount":"([\\d]+"}]}`,
		},
		{
			name: "missing capture group",
			body: `{"formats":[{"id":"x","sender":"yape","kind":"expense","amount":"\\d+"}]}`,
		},
		{
			name: "missing sender",
			body: `{"formats":[{"id":"x","kind":"expense","amount":"([\\d]+)"}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "formats.json")
			if err := os.WriteFile(path, []byte(tt.body), 0o600); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			_, err := Load(path)
			if err == nil {
				t.Fatal("Load(invalid entry) error = nil, want a validation error")
			}
			if !strings.Contains(err.Error(), path) {
				t.Fatalf("error = %q, want it to name %s", err, path)
			}
		})
	}
}

// TestLoadShippedRegistry pins the shipped file: every entry is documented and
// the seeded formats are exactly the known ones, in precedence order.
func TestLoadShippedRegistry(t *testing.T) {
	reg := shipped(t)

	if len(reg.OwnAccountMarkers) == 0 {
		t.Fatal("OwnAccountMarkers = empty, want the own-account markers of the shipped registry")
	}
	wantIDs := []string{"interbank-constancia", "yape-yapeaste", "yape-recibiste", "yape-bcp-yapeo", "yape-bcp-recibido", "card-consumo-consumo", "card-monto-colon-pen", "card-monto-colon-usd", "constancia-transferencia", "transfer-bcp-dolar"}
	if len(reg.Formats) != len(wantIDs) {
		t.Fatalf("Registry has %d formats, want %d", len(reg.Formats), len(wantIDs))
	}
	for i, want := range wantIDs {
		if reg.Formats[i].ID != want {
			t.Fatalf("Formats[%d].ID = %q, want %q (registry order decides precedence)", i, reg.Formats[i].ID, want)
		}
		if reg.Formats[i].Comment == "" {
			t.Fatalf("Formats[%d] (%s) has no comment, want it documented", i, want)
		}
	}
}

// TestExtractSeededFormats covers one real-wording body per shipped format.
func TestExtractSeededFormats(t *testing.T) {
	reg := shipped(t)

	tests := []struct {
		name string
		msg  store.Message
		want ExtractedTx
	}{
		{
			name: "interbank constancia de pago plin",
			msg: message(
				"Interbank Servicio al Cliente <servicioalcliente@netinterbank.com.pe>",
				"Destinatario\nJUAN PEREZ\nDestino\nPlin\nMonto y moneda\nS/ 50.00",
			),
			want: ExtractedTx{
				Direction:    KindExpense,
				AmountCents:  5000,
				Currency:     "PEN",
				Counterparty: "JUAN PEREZ",
				FormatID:     "interbank-constancia",
				Confidence:   0.98,
			},
		},
		{
			name: "yape outgoing",
			msg: message(
				"YAPE Notificaciones <notificaciones@yape.pe>",
				"Yapeaste S/ 120.00 a Maria Torres",
			),
			want: ExtractedTx{
				Direction:    KindExpense,
				AmountCents:  12000,
				Currency:     "PEN",
				Counterparty: "Maria Torres",
				FormatID:     "yape-yapeaste",
				Confidence:   0.98,
			},
		},
		{
			name: "yape incoming",
			msg: message(
				"YAPE Notificaciones <notificaciones@yape.pe>",
				"Recibiste S/ 80.50 de Juan",
			),
			want: ExtractedTx{
				Direction:    KindIncome,
				AmountCents:  8050,
				Currency:     "PEN",
				Counterparty: "Juan",
				FormatID:     "yape-recibiste",
				Confidence:   0.98,
			},
		},
		{
			name: "bcp card consumo",
			msg: message(
				"BCP Notificaciones <notificaciones@notificacionesbcp.com.pe>",
				"Realizaste un consumo de S/ 69.50 con tu Tarjeta de Débito BCP en Rapyd*CINEPLANET.",
			),
			want: ExtractedTx{
				Direction:   KindExpense,
				AmountCents: 6950,
				Currency:    "PEN",
				FormatID:    "card-consumo-consumo",
				Confidence:  0.98,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Extract(tt.msg, reg)
			if !ok {
				t.Fatalf("Extract() matched = false for body %q, want true", tt.msg.BodyText)
			}
			if got != tt.want {
				t.Fatalf("Extract() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestExtractStoreBodies covers the real store bodies the registry gained last:
// the Amex card receipt whose amount is a bare dollar sign, the Interbank
// constancia that labels the amount "Moneda y monto" (inverted word order) and
// the BCP transfer receipt that states the amount as "transferencia de $ X".
// The bodies are copied verbatim from data/messages.json.
func TestExtractStoreBodies(t *testing.T) {
	reg := shipped(t)

	tests := []struct {
		name string
		msg  store.Message
		want ExtractedTx
	}{
		{
			name: "amex card consumption in dollars",
			msg: message(
				"Servicio al cliente <servicioalcliente@netinterbank.com.pe>",
				"UBER BV USD-USD PERUMonto:\r\n                                                                            $ 15.97Fecha:\r\n                                                                            26/11/2026",
			),
			want: ExtractedTx{
				Direction:   KindExpense,
				AmountCents: 1597,
				Currency:    "USD",
				FormatID:    "card-monto-colon-usd",
				Confidence:  0.98,
			},
		},
		{
			name: "interbank constancia de transferencia with inverted amount label",
			msg: message(
				"Interbank Servicio al Cliente <servicioalcliente@netinterbank.com.pe>",
				"Moneda y monto\r\n                                            \r\n                                        \r\n                                        \r\n                                            \r\n                                                S/\r\n                                                100.00\r\n",
			),
			want: ExtractedTx{
				Direction:   KindExpense,
				AmountCents: 10000,
				Currency:    "PEN",
				FormatID:    "constancia-transferencia",
				Confidence:  0.98,
			},
		},
		{
			name: "bcp dollar transfer receipt",
			msg: message(
				"BCP Notificaciones <notificaciones@notificacionesbcp.com.pe>",
				" Hola Diego Paolo,\r\n     Realizaste una transferencia de $ 68.37 desde tu Clasica.\r\n     A continuación, te enviamos los datos de tu operación.\r\n",
			),
			want: ExtractedTx{
				Direction:   KindExpense,
				AmountCents: 6837,
				Currency:    "USD",
				FormatID:    "transfer-bcp-dolar",
				Confidence:  0.98,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Extract(tt.msg, reg)
			if !ok {
				t.Fatalf("Extract() matched = false for body %q, want true", tt.msg.BodyText)
			}
			if got != tt.want {
				t.Fatalf("Extract() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

// TestExtractCardMontoPEN pins the preserved sol behavior of the card receipt
// the dollar entry split off from: "Monto: S/. X" from a Peruvian card stays a
// PEN expense, now under its own id.
func TestExtractCardMontoPEN(t *testing.T) {
	reg := shipped(t)
	msg := message(
		"Servicio al cliente <servicioalcliente@netinterbank.com.pe>",
		"UBER BV PERUMonto:\r\n                                                                            S/. 24.90Fecha:\r\n                                                                            26/11/2026",
	)

	got, ok := Extract(msg, reg)
	if !ok {
		t.Fatal("Extract() matched = false, want true")
	}
	want := ExtractedTx{
		Direction:   KindExpense,
		AmountCents: 2490,
		Currency:    "PEN",
		FormatID:    "card-monto-colon-pen",
		Confidence:  0.98,
	}
	if got != want {
		t.Fatalf("Extract() = %#v, want %#v", got, want)
	}
}

// TestExtractCommaAmount covers the thousands separator of real statements.
func TestExtractCommaAmount(t *testing.T) {
	reg := shipped(t)
	msg := message(
		"servicioalcliente@netinterbank.com.pe",
		"Destinatario\nACME SAC\nDestino\nPlin\nMonto y moneda\nS/ 1,234.56",
	)

	got, ok := Extract(msg, reg)
	if !ok {
		t.Fatal("Extract() matched = false, want true")
	}
	if got.AmountCents != 123456 {
		t.Fatalf("AmountCents = %d, want 123456 (commas are thousands separators)", got.AmountCents)
	}
}

// TestExtractUSDAmount covers the dollar variant: US$ sets USD, not the
// format's PEN default.
func TestExtractUSDAmount(t *testing.T) {
	reg := shipped(t)
	msg := message(
		"servicioalcliente@netinterbank.com.pe",
		"Destinatario\nUBER BV\nDestino\nPlin\nMonto y moneda\nUS$ 1,200.00",
	)

	got, ok := Extract(msg, reg)
	if !ok {
		t.Fatal("Extract() matched = false, want true")
	}
	if got.Currency != "USD" || got.AmountCents != 120000 {
		t.Fatalf("Extract() = %#v, want USD 120000 cents", got)
	}
}

// TestExtractUSDLiteral covers a registry entry whose amount pattern spells the
// currency as "USD" instead of "US$".
func TestExtractUSDLiteral(t *testing.T) {
	reg := custom(t, formatEntry{
		ID:     "usd-literal",
		Sender: "bank",
		Kind:   KindExpense,
		Amount: `total USD\s*([\d,]+(?:\.\d+)?)`,
	})

	got, ok := Extract(message("alerts@bank.example", "total USD 45.90 charged"), reg)
	if !ok {
		t.Fatal("Extract() matched = false, want true")
	}
	if got.Currency != "USD" || got.AmountCents != 4590 {
		t.Fatalf("Extract() = %#v, want USD 4590 cents", got)
	}
}

// TestExtractCaseInsensitive covers case-folding of both the sender and the
// body match.
func TestExtractCaseInsensitive(t *testing.T) {
	reg := shipped(t)

	got, ok := Extract(message("NOTIFICACIONES@YAPE.PE", "YAPEASTE S/ 120.00 A MARIA TORRES"), reg)
	if !ok {
		t.Fatal("Extract() matched = false, want a case-insensitive match")
	}
	if got.FormatID != "yape-yapeaste" || got.AmountCents != 12000 || got.Counterparty != "MARIA TORRES" {
		t.Fatalf("Extract() = %#v, want the yape outgoing format", got)
	}
}

// TestExtractNoMatch covers a body that none of the seeded formats reads: it
// must fall through to the LLM, not produce a partial transaction.
func TestExtractNoMatch(t *testing.T) {
	reg := shipped(t)

	if got, ok := Extract(message("notificaciones@yape.pe", "Gracias por tu compra en Bembos"), reg); ok {
		t.Fatalf("Extract() = %#v, matched = true, want no match", got)
	}
}

// TestExtractFirstFormatWins pins registry order as the precedence rule.
func TestExtractFirstFormatWins(t *testing.T) {
	first, err := compile(formatEntry{ID: "first", Sender: "yape", Kind: KindExpense, Amount: `pago\s*S/\s*([\d.]+)`})
	if err != nil {
		t.Fatalf("compile(first) error = %v", err)
	}
	second, err := compile(formatEntry{ID: "second", Sender: "yape", Kind: KindExpense, Amount: `pago\s*S/\s*([\d.]+)`})
	if err != nil {
		t.Fatalf("compile(second) error = %v", err)
	}

	got, ok := Extract(message("notificaciones@yape.pe", "pago S/ 10.00"), Registry{Formats: []Format{first, second}})
	if !ok {
		t.Fatal("Extract() matched = false, want true")
	}
	if got.FormatID != "first" {
		t.Fatalf("FormatID = %q, want the first matching registry entry", got.FormatID)
	}
}

// TestExtractRequiresDirectionMarker covers the guard entry field: a format
// with a direction pattern only matches bodies that carry it.
func TestExtractRequiresDirectionMarker(t *testing.T) {
	reg := shipped(t)
	msg := message(
		"servicioalcliente@netinterbank.com.pe",
		"Destinatario\nJUAN PEREZ\nDestino\nYape\nCódigo\n123\nMonto y moneda\nS/ 50.00",
	)

	if got, ok := Extract(msg, reg); ok {
		t.Fatalf("Extract() = %#v, matched = true, want the Destino Plin guard to reject it", got)
	}
}
