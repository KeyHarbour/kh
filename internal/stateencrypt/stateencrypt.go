// Package stateencrypt encrypts Terraform state files written to local disk by
// `kh tf sync --encrypt`, and decrypts them when they are read back.
//
// File format (version 1):
//
//	"KHENC" | 0x01 | 12-byte nonce | AES-256-GCM ciphertext and 16-byte tag
//
// The 6-byte header is authenticated as additional data, so a modified header
// fails decryption like a modified ciphertext.
package stateencrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
)

const (
	magic   = "KHENC"
	version = byte(1)
)

// Extension is the file suffix used for encrypted state backups.
const Extension = ".tfstate.enc"

var (
	// ErrNotEncrypted is returned when data does not start with the KHENC header.
	ErrNotEncrypted = errors.New("file is not an encrypted kh state backup")
	// ErrUnsupportedVersion is returned for a header written by a newer kh.
	ErrUnsupportedVersion = errors.New("unsupported encrypted backup version; upgrade kh")
	// ErrDecrypt is returned when the key is wrong or the file is corrupted.
	ErrDecrypt = errors.New("decryption failed: wrong key or corrupted file")
)

func header() []byte {
	return append([]byte(magic), version)
}

// IsEncrypted reports whether data starts with the KHENC header, any version.
func IsEncrypted(data []byte) bool {
	return bytes.HasPrefix(data, []byte(magic))
}

func newGCM(key [32]byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("stateencrypt: create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("stateencrypt: create GCM: %w", err)
	}
	return gcm, nil
}

// Encrypt returns plaintext sealed with AES-256-GCM under key, prefixed with
// the versioned header and a random nonce.
func Encrypt(key [32]byte, plaintext []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	h := header()
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("stateencrypt: generate nonce: %w", err)
	}
	out := make([]byte, 0, len(h)+len(nonce)+len(plaintext)+gcm.Overhead())
	out = append(out, h...)
	out = append(out, nonce...)
	return gcm.Seal(out, nonce, plaintext, h), nil
}

// Decrypt reverses Encrypt. It returns ErrNotEncrypted, ErrUnsupportedVersion
// or ErrDecrypt when the data cannot be opened.
func Decrypt(key [32]byte, data []byte) ([]byte, error) {
	if !IsEncrypted(data) {
		return nil, ErrNotEncrypted
	}
	h := header()
	if len(data) < len(h) || data[len(magic)] != version {
		return nil, ErrUnsupportedVersion
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	rest := data[len(h):]
	if len(rest) < gcm.NonceSize()+gcm.Overhead() {
		return nil, ErrDecrypt
	}
	nonce, sealed := rest[:gcm.NonceSize()], rest[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, sealed, h)
	if err != nil {
		// Never surface the raw GCM error.
		return nil, ErrDecrypt
	}
	return plaintext, nil
}
