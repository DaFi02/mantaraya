// Package boot materializes runtime files from environment variables at
// startup.
package boot

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Environment variables read by Materialize.
const (
	envCredentials    = "FINANCE_AGENT_GMAIL_CREDENTIALS"
	envCredentialsB64 = "FINANCE_AGENT_GMAIL_CREDENTIALS_B64"
)

const (
	// maxDecodedBytes caps the credentials file size accepted from the
	// environment.
	maxDecodedBytes = 64 * 1024
	credentialsMode = 0o600
	dirMode         = 0o755
)

// Materialize writes the base64 credentials to the credentials path on the
// first run, when that file does not exist yet.
//
// It is optional: an empty FINANCE_AGENT_GMAIL_CREDENTIALS_B64 or
// FINANCE_AGENT_GMAIL_CREDENTIALS is a no-op. An existing credentials file
// always wins, so a materialized or manually placed file is never overwritten.
// The decoded content is written atomically with mode 0600 and is never logged.
func Materialize() error {
	encoded := strings.TrimSpace(os.Getenv(envCredentialsB64))
	if encoded == "" {
		return nil
	}
	path := strings.TrimSpace(os.Getenv(envCredentials))
	if path == "" {
		return nil
	}

	switch _, err := os.Stat(path); {
	case err == nil:
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("stat credentials %s: %w", path, err)
	}

	data, err := decode(encoded)
	if err != nil {
		return err
	}
	if err := writeAtomic(path, data); err != nil {
		return fmt.Errorf("write credentials %s: %w", path, err)
	}
	return nil
}

// decode accepts standard or URL-safe base64 and enforces the size cap. Its
// errors never include the encoded value.
func decode(encoded string) ([]byte, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(maxDecodedBytes) {
		return nil, tooLargeError()
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		data, err = base64.URLEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, fmt.Errorf("decode %s: invalid base64", envCredentialsB64)
	}
	if len(data) > maxDecodedBytes {
		return nil, tooLargeError()
	}
	return data, nil
}

func tooLargeError() error {
	return fmt.Errorf("%s: credentials too large, limit is %d decoded bytes", envCredentialsB64, maxDecodedBytes)
}

// writeAtomic creates the parent directory, writes data to a temp file beside
// path with mode 0600 and renames it into place.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".finance-agent-credentials-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(credentialsMode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	renamed = true
	return nil
}
