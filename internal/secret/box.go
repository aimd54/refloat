// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package secret provides at-rest encryption for stored credentials
// (age X25519) and the redaction rules applied to collected data.
package secret

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
)

// Box encrypts and decrypts secrets with a single age identity.
type Box struct {
	identity *age.X25519Identity
}

// LoadOrCreate reads the age identity at path, generating one (0600,
// parent dirs created) on first run. The second return value reports
// whether a new identity was created: callers should tell the user to
// back the file up: without it, stored credentials are unrecoverable.
func LoadOrCreate(path string) (*Box, bool, error) {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Stored keys and ciphertexts are X25519; moving to a post-quantum
		// identity needs a migration of both.
		id, err := age.GenerateX25519Identity() //nolint:staticcheck // deprecated for not being post-quantum
		if err != nil {
			return nil, false, fmt.Errorf("generate age identity: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, false, err
		}
		content := fmt.Sprintf("# refloat secret key: back this file up; without it stored credentials are unrecoverable\n# created: %s\n# public key: %s\n%s\n",
			time.Now().UTC().Format(time.RFC3339), id.Recipient(), id.String())
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return nil, false, fmt.Errorf("write age key file: %w", err)
		}
		return &Box{identity: id}, true, nil
	case err != nil:
		return nil, false, err
	}

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "AGE-SECRET-KEY-") {
			id, err := age.ParseX25519Identity(line)
			if err != nil {
				return nil, false, fmt.Errorf("parse age key file %s: %w", path, err)
			}
			return &Box{identity: id}, false, nil
		}
	}
	return nil, false, fmt.Errorf("age key file %s contains no AGE-SECRET-KEY line", path)
}

// Recipient returns the public key, for display and docs.
func (b *Box) Recipient() string { return b.identity.Recipient().String() }

func (b *Box) Encrypt(plaintext []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, b.identity.Recipient())
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (b *Box) Decrypt(ciphertext []byte) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(ciphertext), b.identity)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
