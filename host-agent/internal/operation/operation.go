package operation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
)

type Result struct {
	State   forgev1alpha1.NodeOperationState `json:"state"`
	Message string                           `json:"message,omitempty"`
}

func Execute(ctx context.Context, desired agentv1.DesiredOperation) Result {
	var err error
	switch desired.Type {
	case forgev1alpha1.NodeOperationPrepare:
		err = prepare(ctx)
	case forgev1alpha1.NodeOperationJoin:
		err = join(ctx, desired)
	case forgev1alpha1.NodeOperationCleanup:
		err = cleanup(ctx)
	default:
		err = fmt.Errorf("unsupported operation type")
	}
	if err != nil {
		return Result{State: forgev1alpha1.NodeOperationFailed, Message: err.Error()}
	}
	return Result{State: forgev1alpha1.NodeOperationSucceeded, Message: strings.ToLower(string(desired.Type)) + " completed"}
}

func prepare(ctx context.Context) error {
	if err := run(ctx, "nvidia-smi", "-L"); err != nil {
		return fmt.Errorf("NVIDIA health validation failed")
	}
	if err := run(ctx, "swapoff", "-a"); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/modules-load.d/forge-kubernetes.conf", []byte("br_netfilter\n"), 0o644); err != nil {
		return fmt.Errorf("configure kernel modules")
	}
	if err := run(ctx, "modprobe", "br_netfilter"); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/sysctl.d/99-forge-kubernetes.conf", []byte("net.bridge.bridge-nf-call-iptables = 1\nnet.bridge.bridge-nf-call-ip6tables = 1\nnet.ipv4.ip_forward = 1\n"), 0o644); err != nil {
		return fmt.Errorf("configure Kubernetes sysctls")
	}
	if err := run(ctx, "sysctl", "--system"); err != nil {
		return err
	}
	if err := ensureContainerd(ctx); err != nil {
		return err
	}
	if err := run(ctx, "systemctl", "enable", "--now", "containerd"); err != nil {
		return fmt.Errorf("containerd is not healthy")
	}
	return nil
}

type commandSpec struct {
	Name string
	Args []string
}

func ensureContainerd(ctx context.Context) error {
	if _, err := exec.LookPath("containerd"); err == nil {
		return nil
	}
	commands, err := containerdInstallCommands(exec.LookPath)
	if err != nil {
		return err
	}
	for _, command := range commands {
		if err := run(ctx, command.Name, command.Args...); err != nil {
			return fmt.Errorf("install containerd with %s: %w", command.Name, err)
		}
	}
	return nil
}

func containerdInstallCommands(lookPath func(string) (string, error)) ([]commandSpec, error) {
	installers := []struct {
		manager  string
		commands []commandSpec
	}{
		{manager: "apt-get", commands: []commandSpec{
			{Name: "apt-get", Args: []string{"update"}},
			{Name: "apt-get", Args: []string{"install", "-y", "containerd"}},
		}},
		{manager: "dnf", commands: []commandSpec{{Name: "dnf", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "yum", commands: []commandSpec{{Name: "yum", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "zypper", commands: []commandSpec{{Name: "zypper", Args: []string{"--non-interactive", "install", "containerd"}}}},
		{manager: "pacman", commands: []commandSpec{{Name: "pacman", Args: []string{"-Sy", "--noconfirm", "containerd"}}}},
		{manager: "apk", commands: []commandSpec{{Name: "apk", Args: []string{"add", "containerd"}}}},
	}
	for _, installer := range installers {
		if _, err := lookPath(installer.manager); err == nil {
			return installer.commands, nil
		}
	}
	return nil, fmt.Errorf("containerd is not installed and no supported package manager was found")
}

func join(ctx context.Context, desired agentv1.DesiredOperation) error {
	if _, err := os.Stat("/etc/kubernetes/kubelet.conf"); err == nil {
		return nil
	}
	if desired.BootstrapData == "" || desired.ProviderID == "" {
		return fmt.Errorf("join payload is incomplete")
	}
	bootstrap := strings.ReplaceAll(desired.BootstrapData, "{{ forge_provider_id }}", desired.ProviderID)
	script, err := RenderCloudConfig([]byte(bootstrap))
	if err != nil {
		return err
	}
	file, err := os.CreateTemp("/run", "forge-bootstrap-*.sh")
	if err != nil {
		return fmt.Errorf("create bootstrap script")
	}
	path := file.Name()
	defer os.Remove(path)
	if err := file.Chmod(0o700); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.WriteString(script); err != nil {
		_ = file.Close()
		return fmt.Errorf("write bootstrap script")
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := run(ctx, "/bin/bash", path); err != nil {
		return fmt.Errorf("kubeadm join bootstrap failed")
	}
	return nil
}

func cleanup(ctx context.Context) error {
	_ = run(ctx, "systemctl", "stop", "kubelet")
	if _, err := exec.LookPath("kubeadm"); err == nil {
		if err := run(ctx, "kubeadm", "reset", "--force"); err != nil {
			return fmt.Errorf("kubeadm reset failed")
		}
	}
	for _, path := range []string{"/etc/kubernetes", "/etc/cni/net.d", "/var/lib/cni", "/var/lib/kubelet"} {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove Kubernetes state")
		}
	}
	for _, name := range []string{"cni0", "flannel.1"} {
		_ = run(ctx, "ip", "link", "delete", name)
	}
	if err := run(ctx, "nvidia-smi", "-L"); err != nil {
		return fmt.Errorf("post-cleanup NVIDIA health validation failed")
	}
	return nil
}

func run(ctx context.Context, name string, args ...string) error {
	commandCtx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	command := exec.CommandContext(commandCtx, name, args...)
	command.Stdout = nil
	command.Stderr = nil
	if err := command.Run(); err != nil {
		return fmt.Errorf("%s failed", name)
	}
	return nil
}

func DecodeDesired(raw []byte) (agentv1.DesiredOperation, error) {
	var desired agentv1.DesiredOperation
	err := json.Unmarshal(raw, &desired)
	return desired, err
}
