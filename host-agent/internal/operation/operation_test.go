package operation

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExecutableInTreePrefersVersionedBinary(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "nvidia-ctk")
	if err := os.WriteFile(path, []byte("test"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := executableInTree(root, "nvidia-ctk"); got != path {
		t.Fatalf("executableInTree() = %q, want %q", got, path)
	}
	if got := executableInTree(root, "missing"); got != "missing" {
		t.Fatalf("missing executable fallback = %q", got)
	}
}

func TestContainerdInstallCommandsSupportCommonLinuxPackageManagers(t *testing.T) {
	tests := []struct {
		manager string
		want    []commandSpec
	}{
		{manager: "apt-get", want: []commandSpec{{Name: "apt-get", Args: []string{"update"}}, {Name: "apt-get", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "dnf", want: []commandSpec{{Name: "dnf", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "yum", want: []commandSpec{{Name: "yum", Args: []string{"install", "-y", "containerd"}}}},
		{manager: "zypper", want: []commandSpec{{Name: "zypper", Args: []string{"--non-interactive", "install", "containerd"}}}},
		{manager: "pacman", want: []commandSpec{{Name: "pacman", Args: []string{"-Sy", "--noconfirm", "containerd"}}}},
		{manager: "apk", want: []commandSpec{{Name: "apk", Args: []string{"add", "containerd"}}}},
	}
	for _, test := range tests {
		t.Run(test.manager, func(t *testing.T) {
			commands, err := containerdInstallCommands(func(name string) (string, error) {
				if name == test.manager {
					return "/usr/bin/" + name, nil
				}
				return "", fmt.Errorf("not found")
			})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(commands, test.want) {
				t.Fatalf("commands = %#v, want %#v", commands, test.want)
			}
		})
	}
}

func TestContainerdInstallCommandsRejectUnsupportedLinux(t *testing.T) {
	_, err := containerdInstallCommands(func(string) (string, error) { return "", fmt.Errorf("not found") })
	if err == nil {
		t.Fatal("expected an error when no supported package manager is available")
	}
}

func TestReconcileContainerdConfigEnablesCRIAndSystemdCgroupOnDockerPackageConfig(t *testing.T) {
	current := []byte(`# Copyright Docker Inc.
disabled_plugins = ["cri"]
`)
	updated, changed, err := reconcileContainerdConfig(current)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected the Docker package configuration to change")
	}
	for _, want := range []string{`disabled_plugins = []`, `[plugins.cri.containerd.runtimes.runc.options]`, `SystemdCgroup = true`} {
		if !bytes.Contains(updated, []byte(want)) {
			t.Fatalf("updated configuration does not contain %q:\n%s", want, updated)
		}
	}
}

func TestReconcileContainerdConfigPreservesOtherDisabledPlugins(t *testing.T) {
	current := []byte(`version = 2
disabled_plugins = ["cri", "aufs"]

[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
  SystemdCgroup = false
`)
	updated, changed, err := reconcileContainerdConfig(current)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected configuration to change")
	}
	text := string(updated)
	if !strings.Contains(text, `disabled_plugins = ["aufs"]`) || strings.Contains(text, `"cri"`) {
		t.Fatalf("disabled plugins were not preserved correctly:\n%s", text)
	}
	if strings.Count(text, "SystemdCgroup = true") != 1 || strings.Contains(text, "SystemdCgroup = false") {
		t.Fatalf("systemd cgroup setting was not reconciled:\n%s", text)
	}
}

func TestReconcileContainerdConfigIsIdempotent(t *testing.T) {
	current := []byte(`version = 2
disabled_plugins = []

[plugins."io.containerd.grpc.v1.cri".containerd.runtimes.runc.options]
  SystemdCgroup = true
`)
	updated, changed, err := reconcileContainerdConfig(current)
	if err != nil {
		t.Fatal(err)
	}
	if changed || !bytes.Equal(updated, current) {
		t.Fatalf("already valid configuration changed:\n%s", updated)
	}
}

func TestReconcileContainerdConfigUsesContainerdTwoRuntimePlugin(t *testing.T) {
	current := []byte(`version = 3
disabled_plugins = []
`)
	updated, changed, err := reconcileContainerdConfig(current)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !bytes.Contains(updated, []byte(`[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]`)) {
		t.Fatalf("containerd 2.x runtime configuration was not added:\n%s", updated)
	}
}

func TestReconcileContainerdConfigUsesContainerdTwoVersionFourRuntimePlugin(t *testing.T) {
	current := []byte(`version = 4
disabled_plugins = []
`)
	updated, changed, err := reconcileContainerdConfig(current)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !bytes.Contains(updated, []byte(`[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]`)) {
		t.Fatalf("containerd 2.3 version-4 runtime configuration was not added:\n%s", updated)
	}
}

func TestManagedContainerdConfigUpgradeDetection(t *testing.T) {
	for name, test := range map[string]struct {
		config string
		want   bool
	}{
		"empty":     {config: "", want: false},
		"legacy v1": {config: `disabled_plugins = ["cri"]`, want: true},
		"version 2": {config: "version = 2\n", want: true},
		"version 3": {config: "version = 3\n", want: false},
		"version 4": {config: "version = 4\n", want: false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := needsManagedContainerdConfigUpgrade([]byte(test.config)); got != test.want {
				t.Fatalf("needsManagedContainerdConfigUpgrade() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestBackupLegacyContainerdConfigPreservesFirstCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("legacy"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := backupLegacyContainerdConfig(path, []byte("legacy")); err != nil {
		t.Fatal(err)
	}
	if err := backupLegacyContainerdConfig(path, []byte("replacement")); err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(path + ".forge-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if string(backup) != "legacy" {
		t.Fatalf("backup = %q", backup)
	}
	if info, err := os.Stat(path + ".forge-legacy"); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("backup mode was not preserved: info=%v err=%v", info, err)
	}
}

func TestDisableSwapInFstabIsPersistentAndIdempotent(t *testing.T) {
	path := t.TempDir() + "/fstab"
	current := "UUID=root / ext4 defaults 0 1\n/swapfile none swap sw 0 0\n# /oldswap none swap sw 0 0\n"
	if err := os.WriteFile(path, []byte(current), 0o640); err != nil {
		t.Fatal(err)
	}
	changed, err := disableSwapInFstab(path)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("expected an active swap entry to be disabled")
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "# forge-disabled-swap /swapfile none swap sw 0 0") || strings.Count(string(updated), "forge-disabled-swap") != 1 {
		t.Fatalf("unexpected fstab contents:\n%s", updated)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("fstab permissions were not preserved: %#o", info.Mode().Perm())
	}
	changed, err = disableSwapInFstab(path)
	if err != nil || changed {
		t.Fatalf("second reconciliation returned changed=%t, err=%v", changed, err)
	}
}

func TestHealthyCRIPluginSupportsContainerdOneAndTwo(t *testing.T) {
	for name, output := range map[string]string{
		"containerd 1.x": "io.containerd.grpc.v1 cri linux/amd64 ok\n",
		"containerd 2.x": "io.containerd.cri.v1 runtime linux/amd64 ok\n",
	} {
		t.Run(name, func(t *testing.T) {
			if !healthyCRIPlugin([]byte(output)) {
				t.Fatalf("healthy plugin was not recognized: %s", output)
			}
		})
	}
	if healthyCRIPlugin([]byte("io.containerd.grpc.v1 cri linux/amd64 error\n")) {
		t.Fatal("unhealthy CRI plugin was accepted")
	}
}
