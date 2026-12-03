package filters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultPath(t *testing.T) {
	if DefaultPath != "./filters.json" {
		t.Fatalf("DefaultPath = %q, want ./filters.json", DefaultPath)
	}
}

func TestLoadMissingFile(t *testing.T) {
	f, err := Load(filepath.Join(t.TempDir(), "filters.json"))
	if err != nil {
		t.Fatalf("Load(missing) error = %v, want nil (filters are optional)", err)
	}
	if len(f.ExcludeSenders) != 0 || len(f.IncludeSenders) != 0 {
		t.Fatalf("Load(missing) = %#v, want no sender filters", f)
	}
	if len(f.MyIdentifiers) != 1 || f.MyIdentifiers[0] != "andia" {
		t.Fatalf("Load(missing).MyIdentifiers = %#v, want the default [andia]", f.MyIdentifiers)
	}
}

func TestLoadMalformedFileNamesPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "filters.json")
	if err := os.WriteFile(path, []byte("{\"exclude_senders\": [\"yape\""), 0o600); err != nil {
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

func TestLoadNormalizesEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "filters.json")
	body := `{
  "exclude_senders": ["  YAPE.PE  ", "News@Example.COM", "   "],
  "include_senders": [" Bank ", ""]
}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}

	f, err := Load(path)
	if err != nil {
		t.Fatalf("Load(valid) error = %v", err)
	}

	assertEntries(t, "ExcludeSenders", f.ExcludeSenders, []string{"yape.pe", "news@example.com"})
	assertEntries(t, "IncludeSenders", f.IncludeSenders, []string{"bank"})
}

func assertEntries(t *testing.T, name string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %#v, want %#v", name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %#v, want %#v", name, got, want)
		}
	}
}

func TestMatchIsCaseInsensitiveSubstring(t *testing.T) {
	f := Filters{ExcludeSenders: []string{"yape.pe"}, IncludeSenders: []string{"bcp.com"}}

	tests := []struct {
		name string
		from string
		want bool
	}{
		{name: "exclude substring", from: "Yape <Notificaciones@YAPE.PE>", want: true},
		{name: "include substring", from: "alertas@bcp.com.pe", want: true},
		{name: "no match", from: "notifications@github.com", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := f.Match(tt.from); got != tt.want {
				t.Fatalf("Match(%q) = %v, want %v", tt.from, got, tt.want)
			}
		})
	}
}

func TestDecisionPrecedence(t *testing.T) {
	f := Filters{
		ExcludeSenders: []string{"yape.pe"},
		IncludeSenders: []string{"yape.pe", "bcp.com.pe"},
	}

	tests := []struct {
		name string
		from string
		want string
	}{
		// Exclude wins over include when both match.
		{name: "exclude wins", from: "notificaciones@yape.pe", want: DecisionExclude},
		{name: "include only", from: "alertas@bcp.com.pe", want: DecisionInclude},
		{name: "unmatched falls to heuristic", from: "notifications@github.com", want: DecisionHeuristic},
		{name: "empty filters", from: "notificaciones@yape.pe", want: DecisionHeuristic},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := f
			if tt.name == "empty filters" {
				in = Filters{}
			}
			if got := Decision(in, tt.from); got != tt.want {
				t.Fatalf("Decision(%q) = %q, want %q", tt.from, got, tt.want)
			}
		})
	}
}

// TestLoadMyIdentifiers covers the own-name markers: they default when the
// field is missing, are normalized when present, and an explicit empty list
// disables the internal-transfer detection.
func TestLoadMyIdentifiers(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{name: "missing field", body: `{"exclude_senders":["yape.pe"]}`, want: []string{"andia"}},
		{name: "explicit list", body: `{"my_identifiers":[" Andia ","Muñoz",""]}`, want: []string{"andia", "muñoz"}},
		{name: "explicit empty", body: `{"my_identifiers":[]}`, want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "filters.json")
			if err := os.WriteFile(path, []byte(tt.body), 0o600); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			f, err := Load(path)
			if err != nil {
				t.Fatalf("Load(valid) error = %v", err)
			}
			assertEntries(t, "MyIdentifiers", f.MyIdentifiers, tt.want)
		})
	}
}
