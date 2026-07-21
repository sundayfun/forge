package controllers

import (
	"context"
	"testing"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestBareMetalLifecycleClaimJoinCleanupAndRelease(t *testing.T) {
	now := time.Now().UTC()
	scheme := bareMetalScheme(t)
	hostClass := &forgev1alpha1.HostClass{ObjectMeta: metav1.ObjectMeta{Name: "baremetal-nvidia"}, Spec: forgev1alpha1.HostClassSpec{Driver: forgev1alpha1.HostDriverBareMetal}}
	node := readyInventoryNode("gpu-a", now)
	provision := testProvision("machine-1")
	bootstrap := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: provision.Spec.BootstrapSecretRef.Name, Namespace: provision.Namespace}, Data: map[string][]byte{"value": []byte("#cloud-config\nruncmd: []\n")}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hostClass, node, provision, bootstrap).WithStatusSubresource(node, provision).Build()
	reconciler := &BareMetalHostProvisionReconciler{Client: kubeClient, Drainer: NoopDrainer{}, Now: func() time.Time { return now }}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(provision)}

	reconcileTimes(t, reconciler, request, 3) // finalizer, claim, prepare
	node = getNode(t, kubeClient, node.Name)
	if node.Status.Assignment == nil || node.Status.Assignment.HostProvisionUID != string(provision.UID) || node.Status.ActiveOperation == nil || node.Status.ActiveOperation.Type != forgev1alpha1.NodeOperationPrepare {
		t.Fatalf("node was not prepared after claim: %#v", node.Status)
	}
	completeOperation(t, kubeClient, node, forgev1alpha1.NodeOperationSucceeded, "prepared")
	reconcileTimes(t, reconciler, request, 1)
	node = getNode(t, kubeClient, node.Name)
	if node.Status.ActiveOperation.Type != forgev1alpha1.NodeOperationJoin || node.Status.Phase != forgev1alpha1.NodePhaseJoining {
		t.Fatalf("join was not issued: %#v", node.Status)
	}
	completeOperation(t, kubeClient, node, forgev1alpha1.NodeOperationSucceeded, "joined")
	reconcileTimes(t, reconciler, request, 1)
	updatedProvision := getProvision(t, kubeClient, provision)
	if updatedProvision.Status.Phase != infrav1.HostProvisionRunning || updatedProvision.Status.ProviderID != "forge://baremetal/gpu-a" {
		t.Fatalf("provision did not become ready: %#v", updatedProvision.Status)
	}

	if err := kubeClient.Delete(t.Context(), updatedProvision); err != nil {
		t.Fatal(err)
	}
	reconcileTimes(t, reconciler, request, 1)
	node = getNode(t, kubeClient, node.Name)
	if node.Status.ActiveOperation == nil || node.Status.ActiveOperation.Type != forgev1alpha1.NodeOperationCleanup {
		t.Fatalf("cleanup was not issued: %#v", node.Status)
	}
	completeOperation(t, kubeClient, node, forgev1alpha1.NodeOperationSucceeded, "clean")
	reconcileTimes(t, reconciler, request, 1)
	node = getNode(t, kubeClient, node.Name)
	if node.Status.Phase != forgev1alpha1.NodePhaseFree || node.Status.Assignment != nil || node.Status.ActiveOperation != nil {
		t.Fatalf("node was not safely released: %#v", node.Status)
	}
	if err := kubeClient.Get(t.Context(), request.NamespacedName, &infrav1.HostProvision{}); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted provision still exists: %v", err)
	}
}

func TestBareMetalStableSelectionAndNoDoubleAllocation(t *testing.T) {
	now := time.Now().UTC()
	scheme := bareMetalScheme(t)
	hostClass := &forgev1alpha1.HostClass{ObjectMeta: metav1.ObjectMeta{Name: "baremetal-nvidia"}, Spec: forgev1alpha1.HostClassSpec{Driver: forgev1alpha1.HostDriverBareMetal}}
	nodeB := readyInventoryNode("gpu-b", now)
	nodeA := readyInventoryNode("gpu-a", now)
	first, second := testProvision("machine-1"), testProvision("machine-2")
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hostClass, nodeB, nodeA, first, second).WithStatusSubresource(nodeA, nodeB, first, second).Build()
	reconciler := &BareMetalHostProvisionReconciler{Client: kubeClient, Now: func() time.Time { return now }}
	reconcileTimes(t, reconciler, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(first)}, 2)
	reconcileTimes(t, reconciler, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(second)}, 2)
	if got := getProvision(t, kubeClient, first).Status.GPUNodeRef; got != "gpu-a" {
		t.Fatalf("first stable selection = %q, want gpu-a", got)
	}
	if got := getProvision(t, kubeClient, second).Status.GPUNodeRef; got != "gpu-b" {
		t.Fatalf("second stable selection = %q, want gpu-b", got)
	}
}

func TestBareMetalOperationTimeoutQuarantinesWithoutReleasingAssignment(t *testing.T) {
	now := time.Now().UTC()
	scheme := bareMetalScheme(t)
	hostClass := &forgev1alpha1.HostClass{ObjectMeta: metav1.ObjectMeta{Name: "baremetal-nvidia"}, Spec: forgev1alpha1.HostClassSpec{Driver: forgev1alpha1.HostDriverBareMetal}}
	node := readyInventoryNode("gpu-a", now)
	provision := testProvision("machine-1")
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hostClass, node, provision).WithStatusSubresource(node, provision).Build()
	reconciler := &BareMetalHostProvisionReconciler{Client: kubeClient, Now: func() time.Time { return now }}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(provision)}
	reconcileTimes(t, reconciler, request, 3)
	now = now.Add(16 * time.Minute)
	// Keep the heartbeat fresh so the operation timeout path is isolated.
	node = getNode(t, kubeClient, node.Name)
	heartbeat := metav1.NewTime(now)
	node.Status.LastHeartbeatTime = &heartbeat
	if err := kubeClient.Status().Update(t.Context(), node); err != nil {
		t.Fatal(err)
	}
	reconcileTimes(t, reconciler, request, 1)
	node = getNode(t, kubeClient, node.Name)
	if node.Status.Phase != forgev1alpha1.NodePhaseQuarantined || node.Status.Assignment == nil {
		t.Fatalf("timed out node was released or not quarantined: %#v", node.Status)
	}
}

func bareMetalScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, forgev1alpha1.AddToScheme, infrav1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return scheme
}

func readyInventoryNode(name string, now time.Time) *forgev1alpha1.GPUNode {
	heartbeat := metav1.NewTime(now)
	return &forgev1alpha1.GPUNode{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid")},
		Spec:       forgev1alpha1.GPUNodeSpec{Address: "192.0.2.10", PlacementLabels: map[string]string{"site": "lab-a"}},
		Status: forgev1alpha1.GPUNodeStatus{
			Phase: forgev1alpha1.NodePhaseFree, CPU: forgev1alpha1.NodeCPUInventory{Architecture: "amd64", Cores: 16}, Memory: "64Gi",
			Disks: []forgev1alpha1.NodeDiskInventory{{Name: "sda", Capacity: "1Ti"}}, OS: forgev1alpha1.NodeOSInventory{Name: "Ubuntu", Version: "24.04"},
			NVIDIAGPU: forgev1alpha1.NVIDIAInventory{Model: "NVIDIA A100", Count: 1, UUIDs: []string{"GPU-1"}}, LastHeartbeatTime: &heartbeat,
		},
	}
}

func testProvision(name string) *infrav1.HostProvision {
	return &infrav1.HostProvision{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "forge-acme", UID: types.UID(name + "-uid"), Labels: map[string]string{"forge.sunday.fun/node-pool": "gpu", "forge.sunday.fun/purpose": "Training"}},
		Spec:       infrav1.HostProvisionSpec{ClusterName: "train", HostClassRef: "baremetal-nvidia", Resources: infrav1.MachineResources{CPUs: 8, Memory: "32Gi", Disk: "100Gi", Architecture: "amd64", GPUModel: "NVIDIA A100", GPUCount: 1}, BootstrapSecretRef: corev1.LocalObjectReference{Name: name + "-bootstrap"}},
	}
}

func reconcileTimes(t *testing.T, reconciler *BareMetalHostProvisionReconciler, request ctrl.Request, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("reconcile %d: %v", i+1, err)
		}
	}
}

func getNode(t *testing.T, kubeClient client.Client, name string) *forgev1alpha1.GPUNode {
	t.Helper()
	node := &forgev1alpha1.GPUNode{}
	if err := kubeClient.Get(t.Context(), types.NamespacedName{Name: name}, node); err != nil {
		t.Fatal(err)
	}
	return node
}

func getProvision(t *testing.T, kubeClient client.Client, original *infrav1.HostProvision) *infrav1.HostProvision {
	t.Helper()
	provision := &infrav1.HostProvision{}
	if err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(original), provision); err != nil {
		t.Fatal(err)
	}
	return provision
}

func completeOperation(t *testing.T, kubeClient client.Client, node *forgev1alpha1.GPUNode, operationState forgev1alpha1.NodeOperationState, message string) {
	t.Helper()
	node = getNode(t, kubeClient, node.Name)
	node.Status.ActiveOperation.State = operationState
	node.Status.ActiveOperation.Message = message
	updated := metav1.Now()
	node.Status.ActiveOperation.LastUpdatedTime = &updated
	if err := kubeClient.Status().Update(t.Context(), node); err != nil {
		t.Fatal(err)
	}
}
