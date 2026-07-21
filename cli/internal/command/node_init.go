package command

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type nodeInitOptions struct {
	Username        string
	PasswordStdin   bool
	ExistingSSHAuth bool
	Playbook        string
	AgentBinary     string
	HelperBinary    string
	RuntimeBundle   string
	AnsibleCommand  string
	AllowTakeover   bool
	RegenerateID    bool
}

type externalCommandRunner func(context.Context, string, []string) error

func newNodeInitCommand(cfg *clientConfig) *cobra.Command {
	arch := envOr("FORGE_BAREMETAL_AGENT_ARCH", "amd64")
	const runtimeVersion = "2.3.3-2"
	opts := nodeInitOptions{
		Playbook:       "ansible/enroll.yml",
		AgentBinary:    "bin/forge-host-agent-linux-" + arch,
		HelperBinary:   "bin/forge-host-helper-linux-" + arch,
		RuntimeBundle:  "bin/forge-baremetal-runtime-" + runtimeVersion + "-linux-" + arch + ".tar.gz",
		AnsibleCommand: "hack/ansible-playbook",
	}
	cmd := &cobra.Command{
		Use:   "init NAME",
		Short: "Initialize a registered node over SSH",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var password string
			if !opts.ExistingSSHAuth {
				var err error
				password, err = readSSHPassword(os.Stdin, os.Stderr, opts.PasswordStdin)
				if err != nil {
					return err
				}
			}
			return initializeNode(cmd.Context(), cfg, args[0], opts, password, runExternalCommand)
		},
	}
	cmd.Flags().StringVar(&opts.Username, "ssh-username", "", "SSH username (required)")
	cmd.Flags().BoolVar(&opts.PasswordStdin, "ssh-password-stdin", false, "read the SSH and sudo password from stdin")
	cmd.Flags().BoolVar(&opts.ExistingSSHAuth, "ssh-existing-auth", false, "use existing OpenSSH config, keys, or agent instead of a password")
	cmd.Flags().StringVar(&opts.Playbook, "playbook", opts.Playbook, "host enrollment Ansible playbook")
	cmd.Flags().StringVar(&opts.AgentBinary, "agent-binary", opts.AgentBinary, "Linux forge-host-agent binary")
	cmd.Flags().StringVar(&opts.HelperBinary, "helper-binary", opts.HelperBinary, "Linux forge-host-helper binary")
	cmd.Flags().StringVar(&opts.RuntimeBundle, "runtime-bundle", opts.RuntimeBundle, "checksum-pinned Linux container runtime bundle")
	cmd.Flags().StringVar(&opts.AnsibleCommand, "ansible-command", opts.AnsibleCommand, "ansible-playbook executable")
	cmd.Flags().BoolVar(&opts.AllowTakeover, "allow-runtime-takeover", false, "disable an empty Docker runtime and replace its containerd state")
	cmd.Flags().BoolVar(&opts.RegenerateID, "regenerate-machine-id", false, "regenerate a cloned host machine ID once during enrollment")
	cmd.MarkFlagsMutuallyExclusive("ssh-password-stdin", "ssh-existing-auth")
	_ = cmd.MarkFlagRequired("ssh-username")
	return cmd
}

func readSSHPassword(input *os.File, output io.Writer, fromStdin bool) (string, error) {
	if fromStdin {
		password, err := bufio.NewReader(io.LimitReader(input, 64*1024)).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", fmt.Errorf("read SSH password: %w", err)
		}
		password = strings.TrimSuffix(strings.TrimSuffix(password, "\n"), "\r")
		if password == "" {
			return "", fmt.Errorf("SSH password is empty")
		}
		return password, nil
	}
	if !term.IsTerminal(int(input.Fd())) {
		return "", fmt.Errorf("stdin is not a terminal; use --ssh-password-stdin")
	}
	_, _ = fmt.Fprint(output, "SSH password: ")
	password, err := term.ReadPassword(int(input.Fd()))
	_, _ = fmt.Fprintln(output)
	if err != nil {
		return "", fmt.Errorf("read SSH password: %w", err)
	}
	if len(password) == 0 {
		return "", fmt.Errorf("SSH password is empty")
	}
	return string(password), nil
}

func initializeNode(ctx context.Context, cfg *clientConfig, name string, opts nodeInitOptions, password string, run externalCommandRunner) error {
	if strings.TrimSpace(opts.Username) == "" {
		return fmt.Errorf("SSH username is required")
	}
	if password == "" && !opts.ExistingSSHAuth {
		return fmt.Errorf("SSH password is required")
	}
	for label, path := range map[string]string{
		"playbook":       opts.Playbook,
		"agent binary":   opts.AgentBinary,
		"helper binary":  opts.HelperBinary,
		"runtime bundle": opts.RuntimeBundle,
	} {
		if err := requireRegularFile(path); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
	}
	if err := verifyRuntimeBundle(opts.RuntimeBundle); err != nil {
		return err
	}

	var node struct {
		Spec struct {
			Address string `json:"address"`
		} `json:"spec"`
	}
	if err := cfg.getJSON(ctx, "/v1/gpu-nodes/"+name, &node); err != nil {
		return fmt.Errorf("get GPU node: %w", err)
	}
	if strings.TrimSpace(node.Spec.Address) == "" {
		return fmt.Errorf("registered GPU node has no management address")
	}

	tempDir, err := os.MkdirTemp("", "forge-node-init-")
	if err != nil {
		return fmt.Errorf("create secure temporary directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	bundle, err := cfg.requestPayload(ctx, http.MethodPost, "/v1/gpu-nodes/"+name+"/enrollments", nil)
	if err != nil {
		return fmt.Errorf("create enrollment bundle: %w", err)
	}
	bundlePath := filepath.Join(tempDir, "enrollment.json")
	if err := writePrivateFile(bundlePath, bundle); err != nil {
		return fmt.Errorf("write enrollment bundle: %w", err)
	}

	host, port, err := splitSSHAddress(node.Spec.Address)
	if err != nil {
		return err
	}
	inventory := map[string]any{"all": map[string]any{"hosts": map[string]any{"forge-target": map[string]any{"ansible_host": host}}}}
	if port != 0 {
		inventory["all"].(map[string]any)["hosts"].(map[string]any)["forge-target"].(map[string]any)["ansible_port"] = port
	}
	inventoryData, err := json.Marshal(inventory)
	if err != nil {
		return err
	}
	inventoryPath := filepath.Join(tempDir, "inventory.json")
	if err := writePrivateFile(inventoryPath, inventoryData); err != nil {
		return fmt.Errorf("write Ansible inventory: %w", err)
	}

	playbook, err := filepath.Abs(opts.Playbook)
	if err != nil {
		return fmt.Errorf("resolve playbook path: %w", err)
	}
	agentBinary, err := filepath.Abs(opts.AgentBinary)
	if err != nil {
		return fmt.Errorf("resolve agent binary path: %w", err)
	}
	helperBinary, err := filepath.Abs(opts.HelperBinary)
	if err != nil {
		return fmt.Errorf("resolve helper binary path: %w", err)
	}
	runtimeBundle, err := filepath.Abs(opts.RuntimeBundle)
	if err != nil {
		return fmt.Errorf("resolve runtime bundle path: %w", err)
	}
	vars := map[string]any{
		"ansible_user":                         opts.Username,
		"ansible_ssh_common_args":              "-o StrictHostKeyChecking=accept-new",
		"forge_enrollment_bundle_path":         bundlePath,
		"forge_agent_binary":                   agentBinary,
		"forge_host_helper_binary":             helperBinary,
		"forge_runtime_bundle":                 runtimeBundle,
		"forge_remove_local_enrollment_bundle": false,
		"forge_allow_runtime_takeover":         opts.AllowTakeover,
		"forge_regenerate_machine_id":          opts.RegenerateID,
	}
	if !opts.ExistingSSHAuth {
		vars["ansible_password"] = password
		vars["ansible_become_password"] = password
	}
	varsData, err := json.Marshal(vars)
	if err != nil {
		return err
	}
	varsPath := filepath.Join(tempDir, "vars.json")
	if err := writePrivateFile(varsPath, varsData); err != nil {
		return fmt.Errorf("write private Ansible variables: %w", err)
	}

	args := []string{"-i", inventoryPath, playbook, "--extra-vars", "@" + varsPath}
	if err := run(ctx, opts.AnsibleCommand, args); err != nil {
		return fmt.Errorf("initialize node %s over SSH: %w", name, err)
	}
	fmt.Fprintf(os.Stderr, "initialized GPU node %s at %s\n", name, node.Spec.Address)
	return nil
}

func verifyRuntimeBundle(path string) error {
	expectedRaw, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return fmt.Errorf("runtime bundle checksum: %w", err)
	}
	fields := strings.Fields(string(expectedRaw))
	if len(fields) == 0 || len(fields[0]) != sha256.Size*2 {
		return fmt.Errorf("runtime bundle checksum is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open runtime bundle: %w", err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("hash runtime bundle: %w", err)
	}
	if !strings.EqualFold(fmt.Sprintf("%x", hash.Sum(nil)), fields[0]) {
		return fmt.Errorf("runtime bundle checksum does not match %s.sha256", path)
	}
	return nil
}

func (cfg *clientConfig) getJSON(ctx context.Context, path string, value any) error {
	payload, err := cfg.requestPayload(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(payload, value); err != nil {
		return fmt.Errorf("decode Forge API response: %w", err)
	}
	return nil
}

func (cfg *clientConfig) requestPayload(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(cfg.API, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	if cfg.Token != "" {
		request.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	response, err := cfg.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("Forge API returned %s: %s", response.Status, strings.TrimSpace(string(payload)))
	}
	return payload, nil
}

func splitSSHAddress(address string) (string, int, error) {
	address = strings.TrimSpace(address)
	if host, rawPort, err := net.SplitHostPort(address); err == nil {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			return "", 0, fmt.Errorf("GPU node address has invalid SSH port %q", rawPort)
		}
		return host, port, nil
	}
	return strings.Trim(address, "[]"), 0, nil
}

func requireRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func writePrivateFile(path string, contents []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func runExternalCommand(ctx context.Context, name string, args []string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
