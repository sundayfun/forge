package command

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDownloadSecretUsesMode0600AndRefusesOverwrite(t *testing.T) {
	client := &http.Client{Timeout: time.Second, Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusCreated, Status: "201 Created", Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"bootstrapToken":"secret"}`))}, nil
	})}
	cfg := &clientConfig{API: "https://forge.invalid", client: client}
	path := filepath.Join(t.TempDir(), "enrollment.json")
	if err := cfg.downloadSecret(http.MethodPost, "/enrollment", path, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("bundle mode = %o, want 600", info.Mode().Perm())
	}
	if err := cfg.downloadSecret(http.MethodPost, "/enrollment", path, false); err == nil {
		t.Fatal("existing enrollment bundle was overwritten without --force")
	}
	if err := cfg.downloadSecret(http.MethodPost, "/enrollment", path, true); err != nil {
		t.Fatalf("forced overwrite failed: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }
