package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeInventoryReadsPinnedManifestAndCgroupMode(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest.json")
	controllers := filepath.Join(dir, "cgroup.controllers")
	if err := os.WriteFile(manifest, []byte(`{"architecture":"amd64","containerdVersion":"2.3.3","runcVersion":"1.5.1","cniPluginsVersion":"1.9.1","criToolsVersion":"1.36.0","nvidiaContainerToolkitVersion":"1.19.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(controllers, []byte("cpu memory"), 0o600); err != nil {
		t.Fatal(err)
	}
	inventory := runtimeInventory(manifest, controllers)
	if inventory.ContainerdVersion != "2.3.3" || inventory.NVIDIAContainerToolkitVersion != "1.19.1" || inventory.CgroupMode != "v2" {
		t.Fatalf("unexpected runtime inventory: %#v", inventory)
	}
}

func TestMachineIDTrimsWhitespace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machine-id")
	if err := os.WriteFile(path, []byte("0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := machineID(path); got != "0123456789abcdef" {
		t.Fatalf("machineID() = %q", got)
	}
}
