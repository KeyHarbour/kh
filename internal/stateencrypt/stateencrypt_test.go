package stateencrypt

import (
	"bytes"
	"errors"
	"testing"
)

var (
	key      = [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}
	otherKey = [32]byte{32, 31, 30}
	state    = []byte(`{"version":4,"serial":7,"lineage":"abc","outputs":{"db_password":{"value":"s3cret"}}}`)
)

func TestRoundTrip(t *testing.T) {
	enc, err := Encrypt(key, state)
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(enc) {
		t.Fatal("IsEncrypted = false for encrypted data")
	}
	if bytes.Contains(enc, []byte("s3cret")) {
		t.Fatal("ciphertext contains the plaintext secret")
	}
	got, err := Decrypt(key, enc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, state) {
		t.Fatalf("Decrypt = %q, want %q", got, state)
	}
}

func TestEncryptUsesFreshNonce(t *testing.T) {
	a, _ := Encrypt(key, state)
	b, _ := Encrypt(key, state)
	if bytes.Equal(a, b) {
		t.Fatal("two encryptions of the same state are identical")
	}
}

func TestDecryptErrors(t *testing.T) {
	enc, err := Encrypt(key, state)
	if err != nil {
		t.Fatal(err)
	}
	flip := func(i int) []byte {
		c := append([]byte(nil), enc...)
		c[i] ^= 0xff
		return c
	}
	versionBumped := append([]byte(nil), enc...)
	versionBumped[len(magic)] = 2

	tests := []struct {
		name string
		key  [32]byte
		data []byte
		want error
	}{
		{"wrong key", otherKey, enc, ErrDecrypt},
		{"tampered ciphertext", key, flip(len(enc) - 1), ErrDecrypt},
		{"tampered nonce", key, flip(len(magic) + 1), ErrDecrypt},
		{"newer version", key, versionBumped, ErrUnsupportedVersion},
		{"plain state", key, state, ErrNotEncrypted},
		{"truncated", key, enc[:len(magic)+4], ErrDecrypt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decrypt(tt.key, tt.data)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Decrypt error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestIsEncrypted(t *testing.T) {
	if IsEncrypted(state) {
		t.Fatal("IsEncrypted = true for plain state")
	}
	if IsEncrypted(nil) {
		t.Fatal("IsEncrypted = true for empty data")
	}
}
