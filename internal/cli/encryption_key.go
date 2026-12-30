package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/KeyHarbour/kh/internal/kherrors"
	"github.com/KeyHarbour/kh/internal/kvencrypt"
)

// resolveEncryptionKey returns the AES-256 key for client-side encryption, or
// nil when encryption is not requested. useEnvKey (--encrypt) reads the
// hex-encoded key from KH_ENCRYPTION_KEY; keyFile reads it from a file. The two
// sources are mutually exclusive.
func resolveEncryptionKey(useEnvKey bool, keyFile string, stderr io.Writer) (*[32]byte, error) {
	if useEnvKey && keyFile != "" {
		return nil, kherrors.ErrConflictingFlags.New("provide either --encrypt (uses KH_ENCRYPTION_KEY) or --encryption-key-file, not both")
	}

	if useEnvKey {
		rawHex := os.Getenv("KH_ENCRYPTION_KEY")
		if rawHex == "" {
			return nil, kherrors.ErrMissingFlag.New("--encrypt requires KH_ENCRYPTION_KEY (or use --encryption-key-file)")
		}
		key, err := kvencrypt.ParseKey(strings.TrimSpace(rawHex))
		if err != nil {
			return nil, kherrors.ErrInvalidValue.Wrap(err.Error(), err)
		}
		return &key, nil
	}

	if keyFile == "" {
		return nil, nil // encryption not requested
	}

	// Warn if the key file is readable by anyone other than the owner.
	// A world- or group-readable key file silently compromises all encrypted data.
	if fi, err := os.Stat(keyFile); err == nil {
		if fi.Mode().Perm()&0o077 != 0 {
			fmt.Fprintf(stderr, "warning: encryption key file %q has permissions %04o — expected 0400 or 0600\n", keyFile, fi.Mode().Perm())
		}
	}
	data, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, kherrors.ErrInvalidValue.Wrapf(err, "cannot read encryption key file: %s", err)
	}
	key, err := kvencrypt.ParseKey(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, kherrors.ErrInvalidValue.Wrap(err.Error(), err)
	}
	return &key, nil
}

// resolveSyncEncryptionKey selects the key for `kh tf sync --encrypt`.
// --encryption-key-file wins; --encrypt reads KH_ENCRYPTION_KEY, or
// KH_ENCRYPTION_KEY_FILE when KH_ENCRYPTION_KEY is not set.
func resolveSyncEncryptionKey(encrypt bool, keyFileFlag string, stderr io.Writer) (*[32]byte, error) {
	if encrypt && keyFileFlag != "" {
		return nil, kherrors.ErrConflictingFlags.New("provide either --encrypt (uses KH_ENCRYPTION_KEY) or --encryption-key-file, not both")
	}
	if keyFileFlag != "" {
		return resolveEncryptionKey(false, keyFileFlag, stderr)
	}
	if os.Getenv("KH_ENCRYPTION_KEY") != "" {
		return resolveEncryptionKey(true, "", stderr)
	}
	if f := os.Getenv("KH_ENCRYPTION_KEY_FILE"); f != "" {
		return resolveEncryptionKey(false, f, stderr)
	}
	return nil, kherrors.ErrMissingFlag.New("--encrypt requires KH_ENCRYPTION_KEY or KH_ENCRYPTION_KEY_FILE (or use --encryption-key-file)")
}
