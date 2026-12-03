package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func sampleMessages() []Message {
	return []Message{
		{
			ID:       "18f0a1",
			ThreadID: "18f0a1",
			From:     "notificaciones@yape.pe",
			Subject:  "Yape: pagaste S/ 25.00",
			Date:     time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			BodyText: "Pagaste S/ 25.00 a Juan Perez.",
		},
		{
			ID:       "18f0b2",
			ThreadID: "18f0b2",
			From:     "alertas@bcp.com.pe",
			Subject:  "Consumo con tu tarjeta",
			Date:     time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			BodyText: "Se realizo un consumo de S/ 120.50.",
		},
	}
}

func TestSaveLoadRoundtrip(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	want := sampleMessages()

	if err := s.SaveMessages(want); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}

	path := filepath.Join(dir, "messages.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}

	got, err := s.LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v, want nil", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadMessages() = %#v, want %#v", got, want)
	}
}

func TestSaveMessagesWritesJSON(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)

	if err := s.SaveMessages(sampleMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "messages.json"))
	if err != nil {
		t.Fatalf("read messages.json: %v", err)
	}
	var decoded []Message
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("messages.json is not valid JSON: %v", err)
	}
	if len(decoded) != 2 {
		t.Fatalf("decoded %d messages, want 2", len(decoded))
	}
}

func TestSaveMessagesAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)

	if err := s.SaveMessages(sampleMessages()); err != nil {
		t.Fatalf("first SaveMessages() error = %v, want nil", err)
	}

	replacement := []Message{
		{
			ID:       "18f0c3",
			ThreadID: "18f0c3",
			From:     "notificaciones@plin.pe",
			Subject:  "Plin: envio realizado",
			Date:     time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC),
			BodyText: "Enviaste S/ 10.00 a Maria.",
		},
	}
	if err := s.SaveMessages(replacement); err != nil {
		t.Fatalf("second SaveMessages() error = %v, want nil", err)
	}

	// A temp-file-then-rename write must leave no partial or temp artifacts
	// behind next to the final file.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	if len(entries) != 1 || entries[0].Name() != "messages.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("data dir entries = %v, want exactly [messages.json]", names)
	}

	got, err := s.LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v, want nil", err)
	}
	if !reflect.DeepEqual(got, replacement) {
		t.Fatalf("LoadMessages() = %#v, want %#v", got, replacement)
	}
}

func TestLoadMessagesMissingFile(t *testing.T) {
	s := New(t.TempDir())

	got, err := s.LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v, want nil for missing file", err)
	}
	if len(got) != 0 {
		t.Fatalf("LoadMessages() = %#v, want empty slice", got)
	}
}

func TestSaveMessagesCreatesDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	s := New(dir)

	if err := s.SaveMessages(sampleMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "messages.json")); err != nil {
		t.Fatalf("stat messages.json: %v", err)
	}
}

func TestSaveMessagesEmptySlice(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)

	if err := s.SaveMessages([]Message{}); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}
	got, err := s.LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v, want nil", err)
	}
	if len(got) != 0 {
		t.Fatalf("LoadMessages() = %#v, want empty slice", got)
	}
}

// TestIDs covers the resume helper: a missing file yields an empty set and a
// saved store yields exactly the stored IDs.
func TestIDs(t *testing.T) {
	s := New(t.TempDir())

	ids, err := s.IDs()
	if err != nil {
		t.Fatalf("IDs() error = %v, want nil for a missing file", err)
	}
	if len(ids) != 0 {
		t.Fatalf("IDs() = %v, want an empty set", ids)
	}

	if err := s.SaveMessages(sampleMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}
	ids, err = s.IDs()
	if err != nil {
		t.Fatalf("IDs() error = %v, want nil", err)
	}
	want := map[string]bool{"18f0a1": true, "18f0b2": true}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("IDs() = %v, want %v", ids, want)
	}
}

// TestMergeMessages covers the resume write: new messages are appended,
// messages with a stored ID replace the stored entry, and everything else stays.
func TestMergeMessages(t *testing.T) {
	s := New(t.TempDir())
	stored := sampleMessages()
	if err := s.SaveMessages(stored); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}

	replaced := stored[0]
	replaced.BodyText = "Pagaste S/ 30.00 a Juan Perez."
	added := Message{
		ID:       "18f0c3",
		ThreadID: "18f0c3",
		From:     "notificaciones@plin.pe",
		Subject:  "Plin: envio realizado",
		Date:     time.Date(2024, 6, 3, 12, 0, 0, 0, time.UTC),
		BodyText: "Enviaste S/ 10.00 a Maria.",
	}

	if err := s.MergeMessages([]Message{replaced, added}); err != nil {
		t.Fatalf("MergeMessages() error = %v, want nil", err)
	}

	got, err := s.LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v, want nil", err)
	}
	want := []Message{replaced, stored[1], added}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadMessages() = %#v, want %#v", got, want)
	}
}

// TestMergeMessagesKeepsStoredMessagesWhenNothingArrives covers a fetch that
// found nothing new: the store keeps its content instead of being truncated.
func TestMergeMessagesKeepsStoredMessagesWhenNothingArrives(t *testing.T) {
	s := New(t.TempDir())
	stored := sampleMessages()
	if err := s.SaveMessages(stored); err != nil {
		t.Fatalf("SaveMessages() error = %v, want nil", err)
	}

	if err := s.MergeMessages(nil); err != nil {
		t.Fatalf("MergeMessages(nil) error = %v, want nil", err)
	}

	got, err := s.LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v, want nil", err)
	}
	if !reflect.DeepEqual(got, stored) {
		t.Fatalf("LoadMessages() = %#v, want the unchanged %#v", got, stored)
	}
}
