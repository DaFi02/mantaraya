package boot

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// secretMarker is embedded in the credentials content of the tests so an error
// message that leaks the value fails the test.
const secretMarker = "SECRET-MARKER-DO-NOT-LOG"

// setBootEnv points the credentials path inside dir and sets the base64 value.
func setBootEnv(t *testing.T, dir, encoded string) string {
	t.Helper()
	path := filepath.Join(dir, "data", "credentials.json")
	t.Setenv(envCredentials, path)
	t.Setenv(envCredentialsB64, encoded)
	return path
}

func encodeCredentials(content string) string {
	return base64.StdEncoding.EncodeToString([]byte(content))
}

// TestMaterializeWritesCredentials covers the happy path: the decoded value is
// written to the credentials path with mode 0600 and the parent dir is created.
func TestMaterializeWritesCredentials(t *testing.T) {
	dir := t.TempDir()
	content := `{"client_id":"id","client_secret":"` + secretMarker + `","refresh_token":"rt"}`
	path := setBootEnv(t, dir, encodeCredentials(content))

	if err := Materialize(); err != nil {
		t.Fatalf("Materialize() error = %v, want nil", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	if string(got) != content {
		t.Fatalf("credentials content = %q, want %q", got, content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s): %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("credentials mode = %o, want 600", perm)
	}
}

// TestMaterializeKeepsExistingFile covers the idempotent rule: an existing
// credentials file wins over the base64 value and is not rewritten or
// re-chmodded.
func TestMaterializeKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := setBootEnv(t, dir, encodeCredentials(`{"client_secret":"`+secretMarker+`"}`))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const existing = `{"client_secret":"already-there"}`
	if err := os.WriteFile(path, []byte(existing), 0o640); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}

	if err := Materialize(); err != nil {
		t.Fatalf("Materialize() error = %v, want nil", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	if string(got) != existing {
		t.Fatalf("credentials content = %q, want the existing %q", got, existing)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s): %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o640 {
		t.Fatalf("credentials mode = %o, want the existing 640", perm)
	}
}

// TestMaterializeInvalidBase64 covers a decode failure: it is an error and no
// credentials file is written.
func TestMaterializeInvalidBase64(t *testing.T) {
	dir := t.TempDir()
	path := setBootEnv(t, dir, secretMarker+"!!!")

	err := Materialize()
	if err == nil {
		t.Fatal("Materialize() error = nil, want a decode error")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("credentials file written despite the decode error: %v", statErr)
	}
}

// TestMaterializeOversized covers the size cap: more than 64KB of decoded
// credentials is rejected before anything is written.
func TestMaterializeOversized(t *testing.T) {
	dir := t.TempDir()
	payload := bytes.Repeat([]byte(secretMarker), maxDecodedBytes/len(secretMarker)+1)
	if len(payload) <= maxDecodedBytes {
		t.Fatalf("test payload is %d bytes, want more than the %d-byte limit", len(payload), maxDecodedBytes)
	}
	path := setBootEnv(t, dir, base64.StdEncoding.EncodeToString(payload))

	err := Materialize()
	if err == nil {
		t.Fatal("Materialize() error = nil, want an oversized error")
	}
	if !strings.Contains(err.Error(), "too large") {
		t.Fatalf("error = %q, want it to name the size limit", err)
	}
	if strings.Contains(err.Error(), secretMarker) {
		t.Fatalf("error = %q, want it to hide the credentials value", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("credentials file written despite the size error: %v", statErr)
	}
}

// TestMaterializeNoopWithoutConfig covers the optional feature: an unset base64
// value or credentials path succeeds and writes nothing.
func TestMaterializeNoopWithoutConfig(t *testing.T) {
	t.Run("unset base64", func(t *testing.T) {
		dir := t.TempDir()
		path := setBootEnv(t, dir, "")

		if err := Materialize(); err != nil {
			t.Fatalf("Materialize() error = %v, want nil", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("credentials file created with the base64 value unset: %v", err)
		}
	})

	t.Run("unset credentials path", func(t *testing.T) {
		t.Setenv(envCredentials, "")
		t.Setenv(envCredentialsB64, encodeCredentials(`{"client_secret":"`+secretMarker+`"}`))

		if err := Materialize(); err != nil {
			t.Fatalf("Materialize() error = %v, want nil", err)
		}
	})
}

// TestMaterializeErrorsHideSecret covers the no-log rule: neither a decode
// error nor a write error may include the value or its encoded form.
func TestMaterializeErrorsHideSecret(t *testing.T) {
	encoded := encodeCredentials(`{"client_secret":"` + secretMarker + `"}`)
	secrets := []string{secretMarker, encoded}

	t.Run("decode failure", func(t *testing.T) {
		dir := t.TempDir()
		setBootEnv(t, dir, secretMarker+"!!!")

		err := Materialize()
		if err == nil {
			t.Fatal("Materialize() error = nil, want a decode error")
		}
		for _, secret := range append(secrets, secretMarker+"!!!") {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error = %q, want it to hide %q", err, secret)
			}
		}
	})

	t.Run("write failure", func(t *testing.T) {
		dir := t.TempDir()
		blocked := filepath.Join(dir, "blocked")
		if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", blocked, err)
		}
		t.Setenv(envCredentials, filepath.Join(blocked, "credentials.json"))
		t.Setenv(envCredentialsB64, encoded)

		err := Materialize()
		if err == nil {
			t.Fatal("Materialize() error = nil, want a write error")
		}
		for _, secret := range secrets {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error = %q, want it to hide %q", err, secret)
			}
		}
	})
}

// TestMaterializeAcceptsURLBase64 covers the fallback encoding: a URL-safe
// base64 value is decoded when the standard alphabet rejects it.
func TestMaterializeAcceptsURLBase64(t *testing.T) {
	dir := t.TempDir()
	content := `{"client_secret":"` + secretMarker + `??>>"}`
	encoded := base64.URLEncoding.EncodeToString([]byte(content))
	if encoded == base64.StdEncoding.EncodeToString([]byte(content)) {
		t.Fatalf("test value %q encodes the same with both alphabets", content)
	}
	path := setBootEnv(t, dir, encoded)

	if err := Materialize(); err != nil {
		t.Fatalf("Materialize() error = %v, want nil", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	if string(got) != content {
		t.Fatalf("credentials content = %q, want %q", got, content)
	}
}
