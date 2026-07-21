package command

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitializeNodeUsesPasswordAuthenticatedSSHWithoutLeakingPasswordInArguments(t *testing.T) {
	assetDir := t.TempDir()
	playbook := writeTestAsset(t, assetDir, "enroll.yml")
	agent := writeTestAsset(t, assetDir, "forge-host-agent")
	helper := writeTestAsset(t, assetDir, "forge-host-helper")

	requests := 0
	httpClient := &http.Client{Timeout: time.Second, Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if got := request.Header.Get("Authorization"); got != "Bearer api-token" {
			t.Fatalf("Authorization = %q, want bearer token", got)
		}
		switch {
		case request.Method == http.MethodGet && request.URL.Path == "/v1/gpu-nodes/gpu-01":
			return jsonResponse(http.StatusOK, `{"spec":{"address":"192.0.2.10:2222"}}`), nil
		case request.Method == http.MethodPost && request.URL.Path == "/v1/gpu-nodes/gpu-01/enrollments":
			return jsonResponse(http.StatusCreated, `{"bootstrapToken":"enrollment-secret"}`), nil
		default:
			t.Fatalf("unexpected request: %s %s", request.Method, request.URL.Path)
			return nil, nil
		}
	})}
	cfg := &clientConfig{API: "https://forge.invalid", Token: "api-token", client: httpClient}
	password := `p a$$word'with-quotes`
	var privateDir string
	run := func(_ context.Context, name string, args []string) error {
		if name != "ansible-playbook-test" {
			t.Fatalf("command = %q", name)
		}
		if strings.Contains(strings.Join(args, " "), password) {
			t.Fatal("SSH password leaked into process arguments")
		}
		if len(args) != 5 || args[0] != "-i" || args[3] != "--extra-vars" || !strings.HasPrefix(args[4], "@") {
			t.Fatalf("unexpected Ansible arguments: %#v", args)
		}
		privateDir = filepath.Dir(args[1])
		assertPrivateDirectory(t, privateDir)

		var inventory struct {
			All struct {
				Hosts map[string]struct {
					Address string `json:"ansible_host"`
					Port    int    `json:"ansible_port"`
				} `json:"hosts"`
			} `json:"all"`
		}
		readJSONFile(t, args[1], &inventory)
		target := inventory.All.Hosts["forge-target"]
		if target.Address != "192.0.2.10" || target.Port != 2222 {
			t.Fatalf("inventory target = %#v", target)
		}

		var variables map[string]any
		readJSONFile(t, strings.TrimPrefix(args[4], "@"), &variables)
		if variables["ansible_user"] != "ubuntu" || variables["ansible_password"] != password || variables["ansible_become_password"] != password {
			t.Fatalf("SSH variables do not contain the requested credentials: %#v", variables)
		}
		bundlePath, _ := variables["forge_enrollment_bundle_path"].(string)
		bundle, err := os.ReadFile(bundlePath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(bundle), "enrollment-secret") {
			t.Fatalf("enrollment bundle = %s", bundle)
		}
		assertMode(t, bundlePath, 0o600)
		assertMode(t, strings.TrimPrefix(args[4], "@"), 0o600)
		assertMode(t, args[1], 0o600)
		return nil
	}

	err := initializeNode(context.Background(), cfg, "gpu-01", nodeInitOptions{
		Username: "ubuntu", Playbook: playbook, AgentBinary: agent, HelperBinary: helper, AnsibleCommand: "ansible-playbook-test",
	}, password, run)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
	if _, err := os.Stat(privateDir); !os.IsNotExist(err) {
		t.Fatalf("private temporary directory was not removed: %v", err)
	}
}

func TestSplitSSHAddress(t *testing.T) {
	tests := []struct {
		address  string
		wantHost string
		wantPort int
	}{
		{address: "gpu.example.test", wantHost: "gpu.example.test"},
		{address: "gpu.example.test:2200", wantHost: "gpu.example.test", wantPort: 2200},
		{address: "2001:db8::10", wantHost: "2001:db8::10"},
		{address: "[2001:db8::10]:2222", wantHost: "2001:db8::10", wantPort: 2222},
	}
	for _, test := range tests {
		t.Run(test.address, func(t *testing.T) {
			host, port, err := splitSSHAddress(test.address)
			if err != nil {
				t.Fatal(err)
			}
			if host != test.wantHost || port != test.wantPort {
				t.Fatalf("splitSSHAddress(%q) = %q, %d; want %q, %d", test.address, host, port, test.wantHost, test.wantPort)
			}
		})
	}
}

func writeTestAsset(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func readJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(contents, value); err != nil {
		t.Fatal(err)
	}
}

func assertPrivateDirectory(t *testing.T, path string) {
	t.Helper()
	assertMode(t, path, 0o700)
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %o, want %o", path, got, want)
	}
}
