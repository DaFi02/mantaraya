package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"finance-agent/internal/store"
)

// TestAnalyzeCountsLLMFailures covers the batch stats: the registry matches are
// counted as deterministic, every other message as a model call, and only the
// calls that failed (transport error, unparseable answer) as failures.
func TestAnalyzeCountsLLMFailures(t *testing.T) {
	reg := shippedFormats(t)
	matched := store.Message{
		ID:       "m1",
		From:     "YAPE Notificaciones <notificaciones@yape.pe>",
		Subject:  "Yapeaste S/ 120.00 a Maria Torres",
		Date:     time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
		BodyText: "Yapeaste S/ 120.00 a Maria Torres",
	}
	msgs := []store.Message{
		matched,
		testMessage("m2", "alertas@bcp.com.pe", "Aviso de tu cuenta"),
		testMessage("m3", "alertas@bcp.com.pe", "Consumo con tu tarjeta"),
		testMessage("m4", "avisos@plin.pe", "Plin: recibiste"),
	}
	client := &fakeClient{responses: []fakeResponse{
		{content: `{"direction":"expense","amount_cents":2500,"currency":"PEN","category":"transfer","source":"yape","confidence":0.9}`},
		{content: "no soy json"},
		{err: errors.New("llm: unexpected status 500")},
	}}

	got, stats, err := Analyze(context.Background(), client, msgs, reg)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	if len(got) != 4 {
		t.Fatalf("Analyze() returned %d transactions, want 4", len(got))
	}

	want := AnalysisStats{Total: 4, Deterministic: 1, LLMCalls: 3, LLMFailures: 2}
	if stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
}

// TestAnalyzeStatsWithoutFailures covers the clean batch: every model call
// succeeded, so no failure is counted.
func TestAnalyzeStatsWithoutFailures(t *testing.T) {
	client := &fakeClient{responses: []fakeResponse{
		{content: `{"direction":"expense","amount_cents":1000,"currency":"PEN","category":"food","source":"yape","confidence":0.8}`},
	}}
	msgs := []store.Message{testMessage("m1", "alertas@bcp.com.pe", "Aviso de tu cuenta")}

	_, stats, err := Analyze(context.Background(), client, msgs, noFormats)
	if err != nil {
		t.Fatalf("Analyze() error = %v, want nil", err)
	}
	want := AnalysisStats{Total: 1, Deterministic: 0, LLMCalls: 1, LLMFailures: 0}
	if stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
}

// TestAnalyzeStatsNilClient covers the programming error: no batch ran, so the
// stats stay zero.
func TestAnalyzeStatsNilClient(t *testing.T) {
	_, stats, err := Analyze(context.Background(), nil, nil, noFormats)
	if err == nil {
		t.Fatal("Analyze(nil client) error = nil, want non-nil")
	}
	if stats != (AnalysisStats{}) {
		t.Fatalf("stats = %+v, want the zero value", stats)
	}
}
