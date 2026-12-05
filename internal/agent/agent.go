package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"finance-agent/internal/formats"
	"finance-agent/internal/llm"
	"finance-agent/internal/store"
)

// Transaction directions understood by the report.
const (
	// DirectionIncome is money coming in.
	DirectionIncome = "income"
	// DirectionExpense is money going out.
	DirectionExpense = "expense"
	// DirectionNone marks an email that is not a money movement at all:
	// promotional, informative or a settings/threshold alert.
	DirectionNone = "none"
	// DirectionUnknown is used when the model could not classify the email.
	DirectionUnknown = "unknown"
)

// DefaultCurrency is assumed when the model does not report one.
const DefaultCurrency = "PEN"

// maxBodyChars bounds how much email body is sent to the model per message.
const maxBodyChars = 4000

// ChatClient is the narrow slice of an OpenAI-compatible client the agent
// needs. llm.Client satisfies it; tests inject a stub.
type ChatClient interface {
	ChatCompletion(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error)
}

var _ ChatClient = (*llm.Client)(nil)

// Transaction is one email classified as a money movement.
type Transaction struct {
	// ID is a stable identifier for the dashboard.
	ID string
	// EmailID is the source message ID from the store.
	EmailID string
	// EmailFrom is the sender of the source message.
	EmailFrom string
	// EmailSubject is the subject of the source message.
	EmailSubject string
	// EmailDate is the date of the source message.
	EmailDate time.Time
	// Direction is one of DirectionIncome, DirectionExpense, DirectionNone or
	// DirectionUnknown.
	Direction string
	// AmountCents is the amount in minor units; 0 when unknown.
	AmountCents int64
	// Currency is the ISO currency code, DefaultCurrency when unknown.
	Currency string
	// Counterparty is the other party of the movement.
	Counterparty string
	// Category is the spending category, e.g. transfer, food, salary.
	Category string
	// Source is the detected channel: yape, plin, bank or other.
	Source string
	// Confidence is the model's self-reported certainty in [0, 1].
	Confidence float64
	// RawEvidence is the trimmed model output the transaction was built from.
	RawEvidence string
	// InternalTransfer is true when the movement ran between the user's own
	// accounts: the counterparty or subject names one of filters.json's
	// my_identifiers, or the body carries one of formats.json's
	// own_account_markers. Internal transfers are reported but never counted as
	// net income or expense.
	InternalTransfer bool
	// DuplicateOf is the ID of the earlier transaction this one repeats
	// (same amount, currency and counterparty inside the dedup window), and
	// empty when the transaction is not a duplicate. Both rows are kept.
	DuplicateOf string
	// FormatID is the formats.json entry that extracted the transaction, and
	// empty when the LLM did the extraction.
	FormatID string
}

// extraction is the JSON object the model is asked to return per email.
type extraction struct {
	Direction    string  `json:"direction"`
	AmountCents  int64   `json:"amount_cents"`
	Currency     string  `json:"currency"`
	Counterparty string  `json:"counterparty"`
	Category     string  `json:"category"`
	Source       string  `json:"source"`
	Confidence   float64 `json:"confidence"`
}

const systemPrompt = `You extract personal finance transactions from Peruvian banking and payment notification emails (Yape, Plin, banks).
Respond ONLY with a JSON object, no markdown fences, no extra text.
The JSON object has exactly these keys:
  "direction": "income", "expense", "none" or "unknown"
  "amount_cents": integer amount in cents without currency symbol, 0 when unknown
  "currency": ISO code such as "PEN" or "USD", "PEN" when unknown
  "counterparty": name of the other party, "" when unknown
  "category": one of "transfer", "food", "transport", "utilities", "salary", "other"
  "source": one of "yape", "plin", "bank", "other"
  "confidence": number between 0 and 1

Only report a transaction when the user's own money moved. If the email is promotional, informative, or a settings/threshold alert with no money movement of the user, respond direction "none" with amount_cents 0 and confidence between 0.85 and 0.99. Never invent an amount the email does not state, and use "unknown" only when you cannot tell whether money moved.

Peruvian format examples, one exact JSON object each:
- "Yapeaste S/ 120.00 a Maria Torres" -> {"direction":"expense","amount_cents":12000,"currency":"PEN","counterparty":"Maria Torres","category":"transfer","source":"yape","confidence":0.95}
- "Recibiste S/ 80.50 de Juan" -> {"direction":"income","amount_cents":8050,"currency":"PEN","counterparty":"Juan","category":"transfer","source":"yape","confidence":0.95}
- "PAGASTE S/ 50.00 A PLIN - COMERCIAL XYZ" -> {"direction":"expense","amount_cents":5000,"currency":"PEN","counterparty":"COMERCIAL XYZ","category":"other","source":"plin","confidence":0.9}
- "COBRASTE S/ 1500.00 de Interbank" -> {"direction":"income","amount_cents":150000,"currency":"PEN","counterparty":"Interbank","category":"transfer","source":"bank","confidence":0.9}
- A debit or credit alert from a bank without an amount, a card marketing email or a "cambios en monto de yapeo" settings alert -> {"direction":"none","amount_cents":0,"currency":"PEN","counterparty":"","category":"other","source":"bank","confidence":0.95}`

// AnalysisStats summarizes one Analyze batch: how many messages it covered, how
// many the deterministic registry answered, and how many of the remaining ones
// needed the model and failed.
type AnalysisStats struct {
	// Total is the number of messages the batch covered.
	Total int
	// Deterministic is how many messages formats.json read without a model
	// call.
	Deterministic int
	// LLMCalls is how many messages were sent to the model.
	LLMCalls int
	// LLMFailures is how many of those calls failed: a transport error, an
	// empty completion or an unparseable answer.
	LLMFailures int
}

// Analyze classifies messages one by one, in order.
//
// A transaction the format registry can read deterministically is built from
// the registry match with no model call; only unmatched messages reach the
// client. A message the model cannot handle (transport error, empty
// completion, unparseable output) yields a Transaction with Direction unknown
// and Confidence 0, and it increments AnalysisStats.LLMFailures; it never
// aborts the batch. The returned error is reserved for programming errors such
// as a nil client.
func Analyze(ctx context.Context, client ChatClient, messages []store.Message, reg formats.Registry) ([]Transaction, AnalysisStats, error) {
	if client == nil {
		return nil, AnalysisStats{}, errors.New("agent: nil LLM client")
	}

	// Sequential on purpose: the batch is small and a single shared API key is
	// better served without concurrency pressure.
	stats := AnalysisStats{Total: len(messages)}
	txs := make([]Transaction, 0, len(messages))
	for _, msg := range messages {
		tx, outcome := analyzeMessage(ctx, client, msg, reg)
		if outcome.deterministic {
			stats.Deterministic++
		} else {
			stats.LLMCalls++
		}
		if outcome.llmFailed {
			stats.LLMFailures++
		}
		txs = append(txs, tx)
	}
	return txs, stats, nil
}

// messageOutcome says how one message was classified, which is what the batch
// stats are built from.
type messageOutcome struct {
	// deterministic is true when formats.json read the message, so the model was
	// never asked.
	deterministic bool
	// llmFailed is true when the model call or its answer was unusable.
	llmFailed bool
}

// analyzeMessage turns one email into a Transaction, degrading to an unknown
// transaction instead of returning an error. It tries the deterministic format
// registry first and falls back to the model for the emails it cannot read; the
// outcome tells the caller whether that fallback was used and whether it failed.
func analyzeMessage(ctx context.Context, client ChatClient, msg store.Message, reg formats.Registry) (Transaction, messageOutcome) {
	tx := Transaction{
		ID:           "tx-" + msg.ID,
		EmailID:      msg.ID,
		EmailFrom:    msg.From,
		EmailSubject: msg.Subject,
		EmailDate:    msg.Date,
		Direction:    DirectionUnknown,
		Currency:     DefaultCurrency,
		Category:     "other",
		Source:       "other",
	}

	if extracted, ok := formats.Extract(msg, reg); ok {
		tx.Direction = normalizeDirection(extracted.Direction)
		tx.AmountCents = absolute(extracted.AmountCents)
		tx.Currency = normalizeCurrency(extracted.Currency)
		tx.Counterparty = extracted.Counterparty
		tx.Confidence = clampConfidence(extracted.Confidence)
		tx.FormatID = extracted.FormatID
		return tx, messageOutcome{deterministic: true}
	}

	resp, err := client.ChatCompletion(ctx, llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt(msg)},
		},
	})
	if err != nil {
		return tx, messageOutcome{llmFailed: true}
	}
	content, err := firstContent(resp)
	if err != nil {
		return tx, messageOutcome{llmFailed: true}
	}
	tx.RawEvidence = strings.TrimSpace(content)

	extracted, err := parseExtraction(content)
	if err != nil {
		return tx, messageOutcome{llmFailed: true}
	}

	tx.Direction = normalizeDirection(extracted.Direction)
	tx.AmountCents = absolute(extracted.AmountCents)
	tx.Currency = normalizeCurrency(extracted.Currency)
	tx.Counterparty = strings.TrimSpace(extracted.Counterparty)
	tx.Category = normalizeLabel(extracted.Category, "other")
	tx.Source = normalizeLabel(extracted.Source, "other")
	tx.Confidence = clampConfidence(extracted.Confidence)
	return tx, messageOutcome{}
}

// userPrompt renders one email as the user turn of the conversation.
func userPrompt(msg store.Message) string {
	body := string([]rune(msg.BodyText))
	if len(body) > maxBodyChars {
		body = body[:maxBodyChars]
	}
	return fmt.Sprintf("From: %s\nSubject: %s\nDate: %s\n\nBody:\n%s\n\nIf this email shows no money movement of the user (promotional, informative, or a settings/threshold alert), answer with direction \"none\" and amount_cents 0.\nReturn the JSON object now.",
		msg.From, msg.Subject, msg.Date.Format(time.RFC3339), body)
}

// firstContent returns the text of the first completion choice.
func firstContent(resp *llm.ChatResponse) (string, error) {
	if resp == nil || len(resp.Choices) == 0 {
		return "", errors.New("agent: empty completion")
	}
	content := resp.Choices[0].Message.Content
	if strings.TrimSpace(content) == "" {
		return "", errors.New("agent: empty completion content")
	}
	return content, nil
}

// parseExtraction decodes the model output, tolerating markdown fences even
// though the prompt asks for none.
func parseExtraction(raw string) (extraction, error) {
	var out extraction
	if err := json.Unmarshal([]byte(trimFences(raw)), &out); err != nil {
		return extraction{}, fmt.Errorf("agent: decode model output: %w", err)
	}
	return out, nil
}

// trimFences strips a leading ```/```json line and a trailing ``` fence.
func trimFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	} else {
		s = strings.TrimPrefix(s, "```")
	}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

// normalizeDirection maps the model's answer onto the supported directions.
func normalizeDirection(raw string) string {
	switch normalizeLabel(raw, "") {
	case DirectionIncome:
		return DirectionIncome
	case DirectionExpense:
		return DirectionExpense
	case DirectionNone:
		return DirectionNone
	}
	return DirectionUnknown
}

// normalizeCurrency upper-cases the code and falls back to DefaultCurrency.
func normalizeCurrency(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return DefaultCurrency
	}
	return code
}

// normalizeLabel lower-cases a free-form label and applies a fallback.
func normalizeLabel(raw, fallback string) string {
	label := strings.ToLower(strings.TrimSpace(raw))
	if label == "" {
		return fallback
	}
	return label
}

// absolute makes the amount non-negative: the direction carries the sign.
func absolute(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// clampConfidence keeps the model's certainty inside [0, 1].
func clampConfidence(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 1:
		return 1
	}
	return v
}
