package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/formats"
	"finance-agent/internal/llm"
	"finance-agent/internal/store"
)

// noFormats disables deterministic extraction, so every test that covers the
// LLM path keeps exercising it.
var noFormats = formats.Registry{}

// shippedFormats loads the registry the repository ships at its root.
func shippedFormats(t *testing.T) formats.Registry {
	t.Helper()
	reg, err := formats.Load(filepath.Join("..", "..", "formats.json"))
	if err != nil {
		t.Fatalf("formats.Load(shipped) error = %v, want nil", err)
	}
	return reg
}

// fakeClient is a stub llm client: it records the requests it receives and
// returns the queued responses in order.
type fakeClient struct {
	responses []fakeResponse
	requests  []llm.ChatRequest
}

type fakeResponse struct {
	content string
	err     error
}

func (f *fakeClient) ChatCompletion(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	f.requests = append(f.requests, req)
	if len(f.responses) == 0 {
		return nil, errors.New("fakeClient: no response queued")
	}
	resp := f.responses[0]
	f.responses = f.responses[1:]
	if resp.err != nil {
		return nil, resp.err
	}
	return &llm.ChatResponse{
		Choices: []llm.Choice{{
			Index:   0,
			Message: llm.ChatMessage{Role: "assistant", Content: resp.content},
		}},
	}, nil
}

func testMessage(id, from, subject string) store.Message {
	return store.Message{
		ID:       id,
		ThreadID: id,
		From:     from,
		Subject:  subject,
		Date:     time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
		BodyText: "Pagaste S/ 25.00 a Juan Perez.",
	}
}

func TestAnalyzeParsesJSON(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"expense","amount_cents":2500,"currency":"PEN","counterparty":"Juan Perez","category":"transfer","source":"yape","confidence":0.9}`,
	}}}
	msg := testMessage("18f0a1", "notificaciones@yape.pe", "Yape: pagaste S/ 25.00")

	got, _, err := Analyze(context.Background(), client, []store.Message{msg}, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 1 {
		t.Fatalf("Analyze() returned %d transactions, want 1", len(got))
	}

	tx := got[0]
	if tx.ID == "" {
		t.Fatalf("Transaction.ID = empty, want a stable id")
	}
	if tx.EmailID != "18f0a1" || tx.EmailFrom != "notificaciones@yape.pe" || tx.EmailSubject != "Yape: pagaste S/ 25.00" {
		t.Fatalf("transaction email fields = %#v, want them copied from the message", tx)
	}
	if !tx.EmailDate.Equal(msg.Date) {
		t.Fatalf("Transaction.EmailDate = %v, want %v", tx.EmailDate, msg.Date)
	}
	if tx.Direction != "expense" {
		t.Fatalf("Transaction.Direction = %q, want %q", tx.Direction, "expense")
	}
	if tx.AmountCents != 2500 {
		t.Fatalf("Transaction.AmountCents = %d, want 2500", tx.AmountCents)
	}
	if tx.Currency != "PEN" {
		t.Fatalf("Transaction.Currency = %q, want PEN", tx.Currency)
	}
	if tx.Counterparty != "Juan Perez" {
		t.Fatalf("Transaction.Counterparty = %q, want %q", tx.Counterparty, "Juan Perez")
	}
	if tx.Category != "transfer" {
		t.Fatalf("Transaction.Category = %q, want %q", tx.Category, "transfer")
	}
	if tx.Source != "yape" {
		t.Fatalf("Transaction.Source = %q, want %q", tx.Source, "yape")
	}
	if tx.Confidence != 0.9 {
		t.Fatalf("Transaction.Confidence = %v, want 0.9", tx.Confidence)
	}
	if tx.RawEvidence == "" {
		t.Fatalf("Transaction.RawEvidence = empty, want the model output")
	}
}

func TestAnalyzeTrimsMarkdownFences(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: "```json\n{\"direction\":\"income\",\"amount_cents\":150000,\"currency\":\"PEN\",\"counterparty\":\"ACME SAC\",\"category\":\"salary\",\"source\":\"bank\",\"confidence\":0.75}\n```",
	}}}

	got, _, err := Analyze(context.Background(), client, []store.Message{testMessage("m1", "alertas@bcp.com.pe", "Abono de haberes")}, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 1 {
		t.Fatalf("Analyze() returned %d transactions, want 1", len(got))
	}
	if got[0].Direction != "income" || got[0].AmountCents != 150000 {
		t.Fatalf("transaction = %#v, want income 150000 cents", got[0])
	}
	if got[0].Confidence != 0.75 {
		t.Fatalf("Transaction.Confidence = %v, want 0.75", got[0].Confidence)
	}
}

func TestAnalyzeContinuesAfterFailures(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{
		{content: `{"direction":"expense","amount_cents":1000,"currency":"PEN","category":"food","source":"yape","confidence":0.8}`},
		{content: "no soy json"},
		{err: errors.New("llm: unexpected status 500")},
		{content: `{"direction":"income","amount_cents":5000,"currency":"PEN","category":"transfer","source":"plin","confidence":0.6}`},
	}}
	msgs := []store.Message{
		testMessage("m1", "notificaciones@yape.pe", "Yape: pagaste S/ 10.00"),
		testMessage("m2", "notificaciones@yape.pe", "Yape: pagaste S/ 20.00"),
		testMessage("m3", "alertas@bcp.com.pe", "Consumo con tu tarjeta"),
		testMessage("m4", "avisos@plin.pe", "Plin: recibiste"),
	}

	got, _, err := Analyze(context.Background(), client, msgs, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil: one bad email must not abort the batch", err)
	}
	if len(got) != 4 {
		t.Fatalf("Analyze() returned %d transactions, want 4", len(got))
	}
	if got[0].Direction != "expense" || got[0].AmountCents != 1000 {
		t.Fatalf("first transaction = %#v, want expense 1000 cents", got[0])
	}
	for _, i := range []int{1, 2} {
		if got[i].Direction != "unknown" {
			t.Fatalf("transaction %d direction = %q, want unknown", i, got[i].Direction)
		}
		if got[i].AmountCents != 0 {
			t.Fatalf("transaction %d amount_cents = %d, want 0", i, got[i].AmountCents)
		}
		if got[i].Confidence != 0 {
			t.Fatalf("transaction %d confidence = %v, want 0", i, got[i].Confidence)
		}
		if got[i].EmailID != msgs[i].ID {
			t.Fatalf("transaction %d email id = %q, want %q", i, got[i].EmailID, msgs[i].ID)
		}
	}
	if got[3].Direction != "income" || got[3].AmountCents != 5000 {
		t.Fatalf("last transaction = %#v, want income 5000 cents", got[3])
	}
	if len(client.requests) != 4 {
		t.Fatalf("client received %d requests, want one per message (4)", len(client.requests))
	}
}

func TestAnalyzeNormalizesAmountCurrencyAndDirection(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{
		{content: `{"direction":"EXPENSE","amount_cents":-1540,"currency":"usd","counterparty":"AMAZON","category":"other","source":"bank","confidence":1.8}`},
		{content: `{"direction":"gasto","amount_cents":0,"currency":"","counterparty":"","category":"","source":"","confidence":0}`},
		{content: `{"direction":"expense","amount_cents":1200,"currency":"PEN","category":"food","source":"yape","confidence":0.5}`},
	}}
	msgs := []store.Message{
		testMessage("m1", "alertas@bcp.com.pe", "Consumo en el exterior"),
		testMessage("m2", "alertas@bcp.com.pe", "Notificacion"),
		testMessage("m3", "no-reply@yape.pe", "Yape: pagaste S/ 12.00"),
	}

	got, _, err := Analyze(context.Background(), client, msgs, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 3 {
		t.Fatalf("Analyze() returned %d transactions, want 3", len(got))
	}
	if got[0].Direction != "expense" {
		t.Fatalf("direction = %q, want lowercase %q", got[0].Direction, "expense")
	}
	if got[0].AmountCents != 1540 {
		t.Fatalf("amount_cents = %d, want 1540 (absolute value)", got[0].AmountCents)
	}
	if got[0].Currency != "USD" {
		t.Fatalf("currency = %q, want USD", got[0].Currency)
	}
	if got[0].Confidence != 1 {
		t.Fatalf("confidence = %v, want clamped to 1", got[0].Confidence)
	}
	if got[1].Direction != "unknown" {
		t.Fatalf("direction = %q, want unknown for an invalid value", got[1].Direction)
	}
	if got[1].Currency != "PEN" {
		t.Fatalf("currency = %q, want default PEN", got[1].Currency)
	}
}

func TestAnalyzeDefaultCurrencyIsPEN(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"expense","amount_cents":990,"currency":"","category":"food","source":"yape","confidence":0.4}`,
	}}}

	got, _, err := Analyze(context.Background(), client, []store.Message{testMessage("m1", "yape", "pago")}, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if got[0].Currency != "PEN" {
		t.Fatalf("currency = %q, want PEN", got[0].Currency)
	}
}

func TestAnalyzePromptRequestsStrictJSON(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"expense","amount_cents":100,"currency":"PEN","category":"food","source":"yape","confidence":0.5}`,
	}}}

	if _, _, err := Analyze(context.Background(), client, []store.Message{testMessage("m1", "notificaciones@yape.pe", "Yape: pagaste S/ 1.00")}, noFormats); err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("client received %d requests, want 1", len(client.requests))
	}

	var all strings.Builder
	for _, m := range client.requests[0].Messages {
		all.WriteString(m.Content)
		all.WriteString("\n")
	}
	prompt := all.String()
	for _, want := range []string{
		"ONLY",
		"JSON object",
		"no markdown fences",
		"Yape: pagaste S/ 1.00",
		"notificaciones@yape.pe",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt = %q, want it to contain %q", prompt, want)
		}
	}
}

func TestAnalyzeRequiresClient(t *testing.T) {
	if _, _, err := Analyze(context.Background(), nil, nil, noFormats); err == nil {
		t.Fatalf("Analyze(nil client) error = nil, want non-nil")
	}
}

// TestAnalyzeKeepsNoneDirection covers the "not a transaction" verdict: when
// the model answers that the email shows no money movement, the stored
// direction keeps that answer instead of degrading it to unknown.
func TestAnalyzeKeepsNoneDirection(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"none","amount_cents":0,"currency":"PEN","counterparty":"","category":"other","source":"other","confidence":0.95}`,
	}}}
	msg := testMessage("p1", "promos@yape.pe", "Yape: Promos de la semana")

	got, _, err := Analyze(context.Background(), client, []store.Message{msg}, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 1 {
		t.Fatalf("Analyze() returned %d transactions, want 1", len(got))
	}
	if got[0].Direction != "none" {
		t.Fatalf("Transaction.Direction = %q, want %q", got[0].Direction, "none")
	}
	if got[0].AmountCents != 0 {
		t.Fatalf("Transaction.AmountCents = %d, want 0", got[0].AmountCents)
	}
	if got[0].Confidence != 0.95 {
		t.Fatalf("Transaction.Confidence = %v, want 0.95", got[0].Confidence)
	}
}

// TestAnalyzeYapeasteExample checks the extraction of the canonical Yape
// outgoing format: "Yapeaste S/ 120.00 a Maria Torres".
func TestAnalyzeYapeasteExample(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"expense","amount_cents":12000,"currency":"PEN","counterparty":"Maria Torres","category":"transfer","source":"yape","confidence":0.95}`,
	}}}
	msg := testMessage("y1", "notificaciones@yape.pe", "Yapeaste S/ 120.00 a Maria Torres")

	got, _, err := Analyze(context.Background(), client, []store.Message{msg}, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 1 {
		t.Fatalf("Analyze() returned %d transactions, want 1", len(got))
	}
	tx := got[0]
	if tx.Direction != "expense" || tx.AmountCents != 12000 || tx.Source != "yape" || tx.Currency != "PEN" || tx.Counterparty != "Maria Torres" {
		t.Fatalf("transaction = %#v, want expense 12000 PEN cents to Maria Torres via yape", tx)
	}
}

// TestAnalyzePromptDocumentsNoneAndPeruvianFormats pins the request text: the
// system message must carry the not-a-transaction rule and the Peruvian
// format examples, and the user message must repeat the not-a-transaction
// reminder.
func TestAnalyzePromptDocumentsNoneAndPeruvianFormats(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"none","amount_cents":0,"currency":"PEN","category":"other","source":"other","confidence":0.9}`,
	}}}

	if _, _, err := Analyze(context.Background(), client, []store.Message{testMessage("m1", "alertas@interbank.pe", "Cambios en monto de yapeo alto")}, noFormats); err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("client received %d requests, want 1", len(client.requests))
	}

	var system, user string
	for _, m := range client.requests[0].Messages {
		switch m.Role {
		case "system":
			system = m.Content
		case "user":
			user = m.Content
		}
	}
	for _, want := range []string{
		`"none"`,
		"promotional",
		"informative",
		"settings/threshold alert",
		"confidence between 0.85 and 0.99",
		"Yapeaste S/ 120.00 a Maria Torres",
		"Recibiste S/ 80.50 de Juan",
		"PAGASTE S/ 50.00 A PLIN",
		"COBRASTE",
		"Interbank",
		"debit or credit alert",
		"no markdown fences",
	} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt =\n%s\nwant it to contain %q", system, want)
		}
	}
	if !strings.Contains(user, `direction "none"`) {
		t.Fatalf("user prompt =\n%s\nwant the not-a-transaction reminder", user)
	}
}

// TestAnalyzeExtractsKnownFormatWithoutLLM covers the regex-first flow: a body
// the registry reads becomes a transaction with no model call, and only the
// unmatched email reaches the fake client.
func TestAnalyzeExtractsKnownFormatWithoutLLM(t *testing.T) {
	reg := shippedFormats(t)
	matched := store.Message{
		ID:       "m1",
		From:     "YAPE Notificaciones <notificaciones@yape.pe>",
		Subject:  "Yapeaste S/ 120.00 a Maria Torres",
		Date:     time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
		BodyText: "Yapeaste S/ 120.00 a Maria Torres",
	}
	unmatched := testMessage("m2", "alertas@bcp.com.pe", "Aviso de tu cuenta")

	client := &fakeClient{responses: []fakeResponse{{
		content: `{"direction":"expense","amount_cents":2500,"currency":"PEN","counterparty":"Juan Perez","category":"transfer","source":"yape","confidence":0.9}`,
	}}}

	got, _, err := Analyze(context.Background(), client, []store.Message{matched, unmatched}, reg)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 2 {
		t.Fatalf("Analyze() returned %d transactions, want 2", len(got))
	}

	tx := got[0]
	if tx.FormatID != "yape-yapeaste" {
		t.Fatalf("matched Transaction.FormatID = %q, want yape-yapeaste", tx.FormatID)
	}
	if tx.Confidence != 0.98 {
		t.Fatalf("matched Transaction.Confidence = %v, want 0.98", tx.Confidence)
	}
	if tx.Direction != "expense" || tx.AmountCents != 12000 || tx.Currency != "PEN" || tx.Counterparty != "Maria Torres" {
		t.Fatalf("matched transaction = %#v, want expense 12000 PEN cents to Maria Torres", tx)
	}

	if got[1].FormatID != "" {
		t.Fatalf("unmatched Transaction.FormatID = %q, want the LLM fallback with no format", got[1].FormatID)
	}
	if got[1].AmountCents != 2500 {
		t.Fatalf("unmatched Transaction.AmountCents = %d, want the LLM answer 2500", got[1].AmountCents)
	}

	if len(client.requests) != 1 {
		t.Fatalf("client received %d requests, want 1 (only the unmatched email)", len(client.requests))
	}
	if !strings.Contains(userContent(client.requests[0]), unmatched.Subject) {
		t.Fatalf("LLM request = %#v, want it to carry the unmatched email", client.requests[0])
	}
}

// TestAnalyzeAllMatchedSkipsLLM covers a batch fully read by the registry: the
// fake client is never called, even though it has no queued answer.
func TestAnalyzeAllMatchedSkipsLLM(t *testing.T) {
	reg := shippedFormats(t)
	client := &fakeClient{}
	msgs := []store.Message{
		{
			ID:       "m1",
			From:     "notificaciones@yape.pe",
			Subject:  "Yapeaste S/ 120.00 a Maria Torres",
			Date:     time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
			BodyText: "Yapeaste S/ 120.00 a Maria Torres",
		},
		{
			ID:       "m2",
			From:     "notificaciones@yape.pe",
			Subject:  "Recibiste S/ 80.50 de Juan",
			Date:     time.Date(2024, 5, 2, 10, 0, 0, 0, time.UTC),
			BodyText: "Recibiste S/ 80.50 de Juan",
		},
	}

	got, _, err := Analyze(context.Background(), client, msgs, reg)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(client.requests) != 0 {
		t.Fatalf("client received %d requests, want 0 for a fully matched batch", len(client.requests))
	}
	if len(got) != 2 || got[0].FormatID != "yape-yapeaste" || got[1].FormatID != "yape-recibiste" {
		t.Fatalf("transactions = %#v, want both extracted by the registry", got)
	}
	if got[1].Direction != "income" || got[1].AmountCents != 8050 {
		t.Fatalf("incoming transaction = %#v, want income 8050 cents", got[1])
	}
}

// userContent returns the user turn of a recorded chat request.
func userContent(req llm.ChatRequest) string {
	for _, msg := range req.Messages {
		if msg.Role == "user" {
			return msg.Content
		}
	}
	return ""
}
