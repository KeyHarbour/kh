package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// recordingServer records the method and body of every request it receives.
type recordingServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
	bodies   []string
}

func newRecordingServer(t *testing.T, getBody string) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		rs.requests = append(rs.requests, r.Method+" "+r.URL.Path)
		rs.bodies = append(rs.bodies, string(body))
		rs.mu.Unlock()
		if r.Method == http.MethodGet {
			io.WriteString(w, getBody)
		}
	}))
	t.Cleanup(rs.Close)
	return rs
}

func TestSyncToHTTP_LocalSourceWritesToDestURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stateFile := filepath.Join(t.TempDir(), "terraform.tfstate")
	if err := os.WriteFile(stateFile, []byte(encTestState), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := newRecordingServer(t, "")

	if out, err := runSyncCapture(t, "--from=local", "--local-path="+stateFile, "--to=http", "--http-dest-url="+dest.URL+"/state"); err != nil {
		t.Fatalf("sync failed: %v\n%s", err, out)
	}
	if len(dest.requests) != 1 || dest.requests[0] != "PUT /state" || dest.bodies[0] != encTestState {
		t.Fatalf("destination received %v, want one PUT /state with the state", dest.requests)
	}
}

func TestSyncToHTTP_HTTPSourceIsNotOverwritten(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	src := newRecordingServer(t, encTestState)
	dest := newRecordingServer(t, "")

	if out, err := runSyncCapture(t, "--from=http", "--http-url="+src.URL+"/old", "--to=http", "--http-dest-url="+dest.URL+"/new"); err != nil {
		t.Fatalf("sync failed: %v\n%s", err, out)
	}
	for _, r := range src.requests {
		if !strings.HasPrefix(r, "GET ") {
			t.Fatalf("source received %q, want only GET requests", r)
		}
	}
	if len(dest.requests) != 1 || dest.requests[0] != "PUT /new" || dest.bodies[0] != encTestState {
		t.Fatalf("destination received %v, want one PUT /new with the state", dest.requests)
	}
}

func TestSyncToHTTP_RejectsSeveralStates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	for _, name := range []string{"a.tfstate", "b.tfstate"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(encTestState), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dest := newRecordingServer(t, "")

	_, err := runSyncCapture(t, "--from=local", "--local-path="+dir, "--to=http", "--http-dest-url="+dest.URL)
	khErr := assertKHError(t, err, "KH-VAL-002")
	if !strings.Contains(khErr.Message, "single URL") {
		t.Fatalf("unexpected message: %s", khErr.Message)
	}
	if len(dest.requests) != 0 {
		t.Fatalf("destination received %v, want no request", dest.requests)
	}
}
