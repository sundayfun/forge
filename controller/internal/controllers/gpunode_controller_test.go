package controllers

import (
	"testing"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
)

func TestValidGPUNodeInventoryAcceptsNonUbuntuLinux(t *testing.T) {
	node := &forgev1alpha1.GPUNode{Status: forgev1alpha1.GPUNodeStatus{
		CPU:       forgev1alpha1.NodeCPUInventory{Cores: 32},
		Memory:    "128Gi",
		Disks:     []forgev1alpha1.NodeDiskInventory{{Name: "nvme0n1", Capacity: "1Ti"}},
		OS:        forgev1alpha1.NodeOSInventory{Name: "Rocky Linux", Version: "9.6"},
		NVIDIAGPU: forgev1alpha1.NVIDIAInventory{Model: "NVIDIA H100", Count: 1, UUIDs: []string{"GPU-1"}},
	}}
	if !validGPUNodeInventory(node) {
		t.Fatal("expected complete non-Ubuntu Linux inventory to be valid")
	}
	node.Status.OS.Name = ""
	if validGPUNodeInventory(node) {
		t.Fatal("expected inventory without an operating system name to be invalid")
	}
}
