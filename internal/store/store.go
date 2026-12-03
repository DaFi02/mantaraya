// Package store persists fetched email messages in a local JSON file.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// messagesFile is the file name used inside the configured data directory.
const messagesFile = "messages.json"

// Message is one email message retrieved from Gmail.
type Message struct {
	ID       string    `json:"id"`
	ThreadID string    `json:"thread_id"`
	From     string    `json:"from"`
	Subject  string    `json:"subject"`
	Date     time.Time `json:"date"`
	BodyText string    `json:"body_text"`
}

// Store reads and writes messages under a single data directory.
type Store struct {
	path string
}

// New returns a Store whose file lives at <dataDir>/messages.json.
func New(dataDir string) *Store {
	return &Store{path: filepath.Join(dataDir, messagesFile)}
}

// SaveMessages replaces the stored messages with messages. The file is written
// to a temporary file in the same directory and then renamed, so readers never
// observe a partially written file.
func (s *Store) SaveMessages(messages []Message) error {
	if messages == nil {
		messages = []Message{}
	}
	data, err := json.MarshalIndent(messages, "", "  ")
	if err != nil {
		return fmt.Errorf("encode messages: %w", err)
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create data dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".messages-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace %s: %w", s.path, err)
	}
	committed = true
	return nil
}

// LoadMessages reads the stored messages. A missing file yields an empty slice
// and no error, which is the normal state before the first fetch.
func (s *Store) LoadMessages() ([]Message, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return []Message{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.path, err)
	}

	var messages []Message
	if err := json.Unmarshal(data, &messages); err != nil {
		return nil, fmt.Errorf("decode %s: %w", s.path, err)
	}
	if messages == nil {
		messages = []Message{}
	}
	return messages, nil
}
