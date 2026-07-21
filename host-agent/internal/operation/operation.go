package operation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	if err := exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "docker.service").Run(); err == nil {
		return fmt.Errorf("Docker is active and shares the containerd socket; disable or remove Docker before preparing this host")
	}
	if err := run(ctx, "nvidia-smi", "-L"); err != nil {
		return fmt.Errorf("NVIDIA health validation failed")
	}
	if err := run(ctx, "swapoff", "-a"); err != nil {
		return err
	}
	if _, err := disableSwapInFstab("/etc/fstab"); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/modules-load.d/forge-kubernetes.conf", []byte("overlay\nbr_netfilter\n"), 0o644); err != nil {
		return fmt.Errorf("configure kernel modules")
	}
	if err := run(ctx, "modprobe", "overlay"); err != nil {
		return err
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
	configChanged, err := configureContainerd(ctx, "/etc/containerd/config.toml")
	if err != nil {
		return err
	}
	nvidiaChanged, err := configureNVIDIAContainerRuntime(ctx, "/etc/containerd/config.toml")
	if err != nil {
		return err
	}
	if err := run(ctx, "systemctl", "enable", "--now", "containerd"); err != nil {
		return fmt.Errorf("containerd is not healthy")
	}
	if configChanged || nvidiaChanged {
		if err := run(ctx, "systemctl", "restart", "containerd"); err != nil {
			return fmt.Errorf("restart containerd after configuring CRI and the NVIDIA runtime")
		}
	}
	if err := validateContainerdCRI(ctx); err != nil {
		return err
	}
	return nil
}

type commandSpec struct {
	Name string
	Args []string
}

const forgeRuntimeCurrent = "/opt/forge/runtime/current"

func runtimeExecutable(name string) string {
	return executableInTree(filepath.Join(forgeRuntimeCurrent, "bin"), name)
}

func nvidiaExecutable(name string) string {
	return executableInTree(filepath.Join(forgeRuntimeCurrent, "nvidia", "usr", "bin"), name)
}

func executableInTree(root, name string) string {
	path := filepath.Join(root, name)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		return path
	}
	return name
}

func disableSwapInFstab(path string) (bool, error) {
	current, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s while disabling persistent swap", path)
	}
	lines := strings.SplitAfter(string(current), "\n")
	changed := false
	for i, line := range lines {
		content := strings.TrimSuffix(line, "\n")
		fields := strings.Fields(content)
		if len(fields) >= 3 && !strings.HasPrefix(strings.TrimSpace(content), "#") && fields[2] == "swap" {
			lines[i] = "# forge-disabled-swap " + line
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat %s while disabling persistent swap", path)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".forge-fstab-*")
	if err != nil {
		return false, fmt.Errorf("create temporary fstab")
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if err := file.Chmod(info.Mode().Perm()); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("preserve fstab permissions")
	}
	if _, err := file.WriteString(strings.Join(lines, "")); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("write persistent swap configuration")
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("sync persistent swap configuration")
	}
	if err := file.Close(); err != nil {
		return false, fmt.Errorf("close persistent swap configuration")
	}
	if err := os.Rename(tempPath, path); err != nil {
		return false, fmt.Errorf("install persistent swap configuration")
	}
	return true, nil
}

func ensureContainerd(ctx context.Context) error {
	containerd := runtimeExecutable("containerd")
	if containerd != "containerd" {
		return nil
	}
	if _, err := exec.LookPath(containerd); err == nil {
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

var (
	disabledPluginsPattern = regexp.MustCompile(`(?m)^([ \t]*disabled_plugins[ \t]*=[ \t]*)\[([^\]\r\n]*)\]([ \t]*(#.*)?)$`)
	systemdCgroupPattern   = regexp.MustCompile(`(?m)^([ \t]*SystemdCgroup[ \t]*=[ \t]*)(true|false)([ \t]*(#.*)?)$`)
	versionTwoPattern      = regexp.MustCompile(`(?m)^[ \t]*version[ \t]*=[ \t]*2[ \t]*(#.*)?$`)
	versionThreePattern    = regexp.MustCompile(`(?m)^[ \t]*version[ \t]*=[ \t]*3[ \t]*(#.*)?$`)
	versionFourPattern     = regexp.MustCompile(`(?m)^[ \t]*version[ \t]*=[ \t]*4[ \t]*(#.*)?$`)
)

func configureContainerd(ctx context.Context, path string) (bool, error) {
	current, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("read containerd configuration")
	}
	managedRuntime := runtimeExecutable("containerd") != "containerd"
	legacyManagedConfig := managedRuntime && needsManagedContainerdConfigUpgrade(current)
	if legacyManagedConfig && len(bytes.TrimSpace(current)) != 0 {
		if err := backupLegacyContainerdConfig(path, current); err != nil {
			return false, err
		}
	}
	if os.IsNotExist(err) || len(bytes.TrimSpace(current)) == 0 || legacyManagedConfig {
		current, err = exec.CommandContext(ctx, runtimeExecutable("containerd"), "config", "default").Output()
		if err != nil {
			return false, fmt.Errorf("generate containerd configuration")
		}
	}
	updated, changed, err := reconcileContainerdConfig(current)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, fmt.Errorf("create containerd configuration directory")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".forge-containerd-*.toml")
	if err != nil {
		return false, fmt.Errorf("create containerd configuration")
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if err := file.Chmod(0o644); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("set containerd configuration permissions")
	}
	if _, err := file.Write(updated); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("write containerd configuration")
	}
	if err := file.Close(); err != nil {
		return false, fmt.Errorf("write containerd configuration")
	}
	if err := os.Rename(tempPath, path); err != nil {
		return false, fmt.Errorf("install containerd configuration")
	}
	return true, nil
}

func needsManagedContainerdConfigUpgrade(current []byte) bool {
	return len(bytes.TrimSpace(current)) != 0 && !versionThreePattern.Match(current) && !versionFourPattern.Match(current)
}

func backupLegacyContainerdConfig(path string, current []byte) error {
	backupPath := path + ".forge-legacy"
	if _, err := os.Stat(backupPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect legacy containerd configuration backup")
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.WriteFile(backupPath, current, mode); err != nil {
		return fmt.Errorf("back up legacy containerd configuration")
	}
	return nil
}

func reconcileContainerdConfig(current []byte) ([]byte, bool, error) {
	config := string(current)
	if strings.TrimSpace(config) == "" {
		return nil, false, fmt.Errorf("containerd generated an empty configuration")
	}
	updated := disabledPluginsPattern.ReplaceAllStringFunc(config, func(line string) string {
		parts := disabledPluginsPattern.FindStringSubmatch(line)
		var plugins []string
		for _, raw := range strings.Split(parts[2], ",") {
			plugin := strings.Trim(strings.TrimSpace(raw), `"'`)
			if plugin != "" && plugin != "cri" {
				plugins = append(plugins, fmt.Sprintf("%q", plugin))
			}
		}
		return parts[1] + "[" + strings.Join(plugins, ", ") + "]" + parts[3]
	})

	if systemdCgroupPattern.MatchString(updated) {
		updated = systemdCgroupPattern.ReplaceAllStringFunc(updated, func(line string) string {
			parts := systemdCgroupPattern.FindStringSubmatch(line)
			return parts[1] + "true" + parts[3]
		})
	} else {
		header := `[plugins.cri.containerd.runtimes.runc.options]`
		switch {
		case versionThreePattern.MatchString(updated), versionFourPattern.MatchString(updated):
			header = `[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]`
		case versionTwoPattern.MatchString(updated):
			header = `[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]`
		}
		updated = addContainerdOption(updated, header, "  SystemdCgroup = true")
	}
	return []byte(updated), updated != config, nil
}

func configureNVIDIAContainerRuntime(ctx context.Context, path string) (bool, error) {
	nvidiaCTK := nvidiaExecutable("nvidia-ctk")
	if nvidiaCTK == "nvidia-ctk" {
		if _, err := exec.LookPath(nvidiaCTK); err != nil {
			return false, fmt.Errorf("nvidia-ctk is not installed; enroll the host with the Forge runtime bundle")
		}
	}
	if _, err := os.Stat(path); err != nil {
		return false, fmt.Errorf("read containerd configuration before NVIDIA setup")
	}
	command := exec.CommandContext(ctx, nvidiaCTK, "runtime", "configure", "--runtime=containerd", "--config="+path, "--runtime-path=/usr/local/bin/nvidia-container-runtime")
	output, err := command.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		return false, fmt.Errorf("configure NVIDIA container runtime: %s", message)
	}
	// Recent nvidia-ctk releases also write an imported conf.d drop-in. Always
	// restart after a successful configuration so changes outside the main file
	// are not missed.
	return true, nil
}

func addContainerdOption(config, header, option string) string {
	headerPattern := regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(header) + `[ \t]*$`)
	if location := headerPattern.FindStringIndex(config); location != nil {
		lineEnd := strings.IndexByte(config[location[1]:], '\n')
		if lineEnd < 0 {
			return config + "\n" + option + "\n"
		}
		insertAt := location[1] + lineEnd + 1
		return config[:insertAt] + option + "\n" + config[insertAt:]
	}
	if !strings.HasSuffix(config, "\n") {
		config += "\n"
	}
	return config + "\n" + header + "\n" + option + "\n"
}

func validateContainerdCRI(ctx context.Context) error {
	output, err := exec.CommandContext(ctx, runtimeExecutable("ctr"), "plugins", "ls").Output()
	if err != nil || !healthyCRIPlugin(output) {
		return fmt.Errorf("containerd CRI plugin is not healthy")
	}
	crictl := runtimeExecutable("crictl")
	if crictl == "crictl" {
		if _, err := exec.LookPath(crictl); err != nil {
			return fmt.Errorf("crictl is not installed; enroll the host with the Forge runtime bundle")
		}
	}
	if err := run(ctx, crictl, "--runtime-endpoint", "unix:///run/containerd/containerd.sock", "info"); err != nil {
		return fmt.Errorf("containerd CRI endpoint is not healthy")
	}
	return nil
}

func healthyCRIPlugin(output []byte) bool {
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[len(fields)-1] != "ok" {
			continue
		}
		if fields[0] == "io.containerd.grpc.v1" && fields[1] == "cri" {
			return true
		}
		if fields[0] == "io.containerd.cri.v1" && fields[1] == "runtime" {
			return true
		}
	}
	return false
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
