package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/KeyHarbour/kh/internal/khclient"
	"github.com/KeyHarbour/kh/internal/kvencrypt"
	"github.com/KeyHarbour/kh/internal/stateencrypt"
)

const (
	testKeyHex   = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	otherKeyHex  = "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100"
	encTestState = `{"version":4,"terraform_version":"1.9.0","serial":3,"lineage":"abc","outputs":{"db_password":{"value":"s3cret"}}}`
)

func testKey(t *testing.T, hexKey string) [32]byte {
	t.Helper()
	k, err := kvencrypt.ParseKey(hexKey)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// isolateEncryptionEnv gives each test a clean config and key environment.
func isolateEncryptionEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KH_ENCRYPTION_KEY", "")
	t.Setenv("KH_ENCRYPTION_KEY_FILE", "")
}

func runSyncCapture(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newSyncCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetContext(context.Background())
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// stateServer serves body on GET, like a Terraform HTTP backend.
func stateServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// khUploadServer mocks the KeyHarbour endpoints used by --to=keyharbour and
// records the uploaded state content.
func khUploadServer(t *testing.T) (projectUUID string, uploads *[]string) {
	t.Helper()
	projectUUID = "a1b2c3d4-a1b2-c3d4-e5f6-a1b2c3d4e5f6"
	workspaceUUID := "f1e2d3c4-b5a6-7890-1234-567890abcdef"
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/projects/"+projectUUID, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(khclient.Project{UUID: projectUUID, Name: "my-project"})
	})
	mux.HandleFunc(fmt.Sprintf("/api/v2/projects/%s/workspaces", projectUUID), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]khclient.Workspace{{UUID: workspaceUUID, Name: "prod"}})
	})
	mux.HandleFunc(fmt.Sprintf("/api/v2/workspaces/%s/statefiles", workspaceUUID), func(w http.ResponseWriter, r *http.Request) {
		var req khclient.CreateStatefileRequest
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		got = append(got, req.Content)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"status":"created"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("KH_ENDPOINT", srv.URL)
	t.Setenv("KH_TOKEN", "dummy-token")
	return projectUUID, &got
}

func writeEncrypted(t *testing.T, path, hexKey, content string) {
	t.Helper()
	enc, err := stateencrypt.Encrypt(testKey(t, hexKey), []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, enc, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSyncEncrypt_BackupToLocalWritesEncryptedFile(t *testing.T) {
	isolateEncryptionEnv(t)
	t.Setenv("KH_ENCRYPTION_KEY", testKeyHex)
	srv := stateServer(t, encTestState)
	out := filepath.Join(t.TempDir(), "backups", "prod.tfstate.enc")

	if _, err := runSyncCapture(t, "--from=http", "--http-url="+srv.URL, "--to=local", "--local-out="+out, "--encrypt"); err != nil {
		t.Fatalf("sync failed: %v", err)
	}

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !stateencrypt.IsEncrypted(raw) {
		t.Fatal("backup is not encrypted")
	}
	if bytes.Contains(raw, []byte("s3cret")) {
		t.Fatal("backup contains a plaintext secret")
	}
	if fi, _ := os.Stat(out); fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup permissions = %04o, want 0600", fi.Mode().Perm())
	}
	plain, err := stateencrypt.Decrypt(testKey(t, testKeyHex), raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != encTestState {
		t.Fatalf("decrypted backup = %q, want %q", plain, encTestState)
	}
}

func TestSyncEncrypt_KeyFileFlag(t *testing.T) {
	isolateEncryptionEnv(t)
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "backup.key")
	if err := os.WriteFile(keyFile, []byte(testKeyHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := stateServer(t, encTestState)
	out := filepath.Join(dir, "prod.tfstate.enc")

	if _, err := runSyncCapture(t, "--from=http", "--http-url="+srv.URL, "--to=local", "--local-out="+out, "--encryption-key-file="+keyFile); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	raw, _ := os.ReadFile(out)
	if _, err := stateencrypt.Decrypt(testKey(t, testKeyHex), raw); err != nil {
		t.Fatalf("backup does not decrypt with the key file: %v", err)
	}
}

func TestSyncEncrypt_RestoreUploadsDecryptedState(t *testing.T) {
	isolateEncryptionEnv(t)
	t.Setenv("KH_ENCRYPTION_KEY", testKeyHex)
	backup := filepath.Join(t.TempDir(), "prod.tfstate.enc")
	writeEncrypted(t, backup, testKeyHex, encTestState)
	projectUUID, uploads := khUploadServer(t)

	if out, err := runSyncCapture(t, "--from=local", "--local-path="+backup, "--kh-project="+projectUUID, "--kh-workspace=prod", "--encrypt"); err != nil {
		t.Fatalf("restore failed: %v\n%s", err, out)
	}
	if len(*uploads) != 1 || (*uploads)[0] != encTestState {
		t.Fatalf("uploaded content = %q, want the decrypted state", *uploads)
	}
}

func TestSyncEncrypt_RefusesEncryptedFileWithoutFlag(t *testing.T) {
	isolateEncryptionEnv(t)
	backup := filepath.Join(t.TempDir(), "prod.tfstate.enc")
	writeEncrypted(t, backup, testKeyHex, encTestState)
	projectUUID, uploads := khUploadServer(t)

	out, err := runSyncCapture(t, "--from=local", "--local-path="+backup, "--kh-project="+projectUUID, "--kh-workspace=prod")
	assertKHError(t, err, "KH-PART-001")
	if !strings.Contains(out, "encrypted backup") {
		t.Fatalf("output does not explain the encrypted file:\n%s", out)
	}
	if len(*uploads) != 0 {
		t.Fatalf("an encrypted file was uploaded as state: %q", *uploads)
	}
}

func TestSyncEncrypt_WrongKeyFails(t *testing.T) {
	isolateEncryptionEnv(t)
	t.Setenv("KH_ENCRYPTION_KEY", otherKeyHex)
	backup := filepath.Join(t.TempDir(), "prod.tfstate.enc")
	writeEncrypted(t, backup, testKeyHex, encTestState)
	projectUUID, uploads := khUploadServer(t)

	out, err := runSyncCapture(t, "--from=local", "--local-path="+backup, "--kh-project="+projectUUID, "--kh-workspace=prod", "--encrypt")
	assertKHError(t, err, "KH-PART-001")
	if !strings.Contains(out, stateencrypt.ErrDecrypt.Error()) {
		t.Fatalf("output does not report the decryption failure:\n%s", out)
	}
	if len(*uploads) != 0 {
		t.Fatalf("state was uploaded despite the wrong key: %q", *uploads)
	}
}

func TestSyncEncrypt_DirectoryRestorePicksEncryptedFiles(t *testing.T) {
	isolateEncryptionEnv(t)
	t.Setenv("KH_ENCRYPTION_KEY", testKeyHex)
	dir := t.TempDir()
	writeEncrypted(t, filepath.Join(dir, "prod.tfstate.enc"), testKeyHex, encTestState)
	if err := os.WriteFile(filepath.Join(dir, "plain.tfstate"), []byte(encTestState), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	t.Cleanup(srv.Close)

	prev := outputFormat
	outputFormat = "json"
	t.Cleanup(func() { outputFormat = prev })

	out, err := runSyncCapture(t, "--from=local", "--local-path="+dir, "--to=http", "--http-dest-url="+srv.URL, "--encrypt", "--dry-run")
	if err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, out)
	}
	var summary struct {
		Count     int  `json:"count"`
		Encrypted bool `json:"encrypted"`
		Items     []struct {
			Key string `json:"key"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &summary); err != nil {
		t.Fatalf("invalid JSON summary: %v\n%s", err, out)
	}
	if summary.Count != 1 || !strings.HasSuffix(summary.Items[0].Key, ".tfstate.enc") || !summary.Encrypted {
		t.Fatalf("dry run picked %+v, want only prod.tfstate.enc", summary)
	}
	if calls.Load() != 0 {
		t.Fatal("dry run contacted the destination")
	}
}

func TestSyncEncrypt_Validation(t *testing.T) {
	tests := []struct {
		name     string
		env      string
		args     []string
		wantCode string
	}{
		{"no local side", testKeyHex, []string{"--from=http", "--http-url=http://127.0.0.1:1", "--to=http", "--http-dest-url=http://127.0.0.1:1", "--encrypt"}, "KH-VAL-002"},
		{"both sides local", testKeyHex, []string{"--from=local", "--local-path=a.tfstate", "--to=local", "--local-out=b.tfstate.enc", "--encrypt"}, "KH-VAL-002"},
		{"missing key", "", []string{"--from=http", "--http-url=http://127.0.0.1:1", "--to=local", "--local-out=b.tfstate.enc", "--encrypt"}, "KH-VAL-001"},
		{"malformed key", "not-hex", []string{"--from=http", "--http-url=http://127.0.0.1:1", "--to=local", "--local-out=b.tfstate.enc", "--encrypt"}, "KH-VAL-002"},
		{"both key flags", testKeyHex, []string{"--from=http", "--http-url=http://127.0.0.1:1", "--to=local", "--local-out=b.tfstate.enc", "--encrypt", "--encryption-key-file=k"}, "KH-VAL-004"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateEncryptionEnv(t)
			t.Setenv("KH_ENCRYPTION_KEY", tt.env)
			_, err := runSyncCapture(t, tt.args...)
			assertKHError(t, err, tt.wantCode)
		})
	}
}
