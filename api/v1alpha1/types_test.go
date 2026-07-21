package v1alpha1

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestAPIGroup(t *testing.T) {
	if Group != "forge.sunday.fun" {
		t.Fatalf("Group = %q, want forge.sunday.fun", Group)
	}
}

func TestPhaseOneResourcesAreRegistered(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for _, object := range []runtime.Object{&HostClass{}, &HostClassList{}, &ArtifactStore{}, &ArtifactStoreList{}} {
		gvks, _, err := scheme.ObjectKinds(object)
		if err != nil {
			t.Fatalf("ObjectKinds(%T): %v", object, err)
		}
		if len(gvks) != 1 || gvks[0].GroupVersion() != GroupVersion {
			t.Fatalf("ObjectKinds(%T) = %v, want one %s kind", object, gvks, GroupVersion)
		}
	}
}

func TestGPUNodeDeepCopyDoesNotAliasInventoryOrIntent(t *testing.T) {
	now := metav1.Now()
	enabled := false
	node := &GPUNode{
		Spec: GPUNodeSpec{Enabled: &enabled, PlacementLabels: map[string]string{"site": "lab-a"}},
		Status: GPUNodeStatus{
			Disks:     []NodeDiskInventory{{Name: "nvme0n1", Capacity: "1Ti"}},
			NVIDIAGPU: NVIDIAInventory{UUIDs: []string{"GPU-1"}},
			ActiveOperation: &NodeOperationStatus{
				ID:              "prepare-1",
				LastUpdatedTime: &now,
			},
		},
	}

	copy := node.DeepCopy()
	*copy.Spec.Enabled = true
	copy.Spec.PlacementLabels["site"] = "lab-b"
	copy.Status.Disks[0].Name = "nvme1n1"
	copy.Status.NVIDIAGPU.UUIDs[0] = "GPU-2"
	copy.Status.ActiveOperation.ID = "prepare-2"

	if *node.Spec.Enabled || node.Spec.PlacementLabels["site"] != "lab-a" || node.Status.Disks[0].Name != "nvme0n1" || node.Status.NVIDIAGPU.UUIDs[0] != "GPU-1" || node.Status.ActiveOperation.ID != "prepare-1" {
		t.Fatalf("DeepCopy aliased the source: %#v", node)
	}
}
