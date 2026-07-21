package controllers

import (
	"context"
	"strings"
	"testing"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEndpointPortIsStableAndInLocalRange(t *testing.T) {
	cluster := &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "forge-acme", Name: "training"}}
	first := endpointPort(cluster)
	second := endpointPort(cluster.DeepCopy())
	if first != second {
		t.Fatalf("endpoint port changed: %d != %d", first, second)
	}
	if first < 16443 || first >= 16943 {
		t.Fatalf("endpoint port %d is outside the reserved range", first)
	}
}

func TestReadyNodesSumsOnlyReferencedNodePools(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)
	cluster := &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "forge-acme", Name: "training"}}
	pools := []runtime.Object{
		&forgev1alpha1.NodePool{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: "gpu-a"}, Spec: forgev1alpha1.NodePoolSpec{ClusterRef: cluster.Name}, Status: forgev1alpha1.NodePoolStatus{ReadyReplicas: 2}},
		&forgev1alpha1.NodePool{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: "other"}, Spec: forgev1alpha1.NodePoolSpec{ClusterRef: "inference"}, Status: forgev1alpha1.NodePoolStatus{ReadyReplicas: 5}},
	}
	objects := make([]runtime.Object, len(pools))
	copy(objects, pools)
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).Build()
	reconciler := &WorkloadClusterReconciler{Client: kubeClient}
	ready, err := reconciler.readyNodes(ctx, cluster)
	if err != nil {
		t.Fatal(err)
	}
	if ready != 2 {
		t.Fatalf("ready nodes = %d, want 2", ready)
	}
}

func TestRewriteKubeconfigUsesHostRelay(t *testing.T) {
	raw := validKubeconfig()
	rewritten, err := rewriteKubeconfig(raw, "https://127.0.0.1:16443")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rewritten), "https://127.0.0.1:16443") {
		t.Fatalf("rewritten kubeconfig does not contain relay endpoint: %s", rewritten)
	}
}

func TestRewriteKubeconfigRejectsEmptyConfig(t *testing.T) {
	if _, err := rewriteKubeconfig(nil, "https://127.0.0.1:16443"); err == nil {
		t.Fatal("expected an empty kubeconfig error")
	}
}

func TestEnsureUserKubeconfigRepairsInvalidCopy(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cluster := &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "forge-acme", Name: "training", UID: "cluster-uid"}}
	existing := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.Name + "-forge-admin-kubeconfig"}, Data: map[string][]byte{"value": []byte("apiVersion: v1\nkind: Config\n")}}
	source := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.Name + "-kubeconfig"}, Data: map[string][]byte{"value": validKubeconfig()}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing, source).Build()
	reconciler := &WorkloadClusterReconciler{Client: kubeClient}
	name, ready, err := reconciler.ensureUserKubeconfig(ctx, cluster, 16443)
	if err != nil {
		t.Fatal(err)
	}
	if !ready || name != existing.Name {
		t.Fatalf("name = %q, ready = %t", name, ready)
	}
	repaired := &corev1.Secret{}
	if err := kubeClient.Get(ctx, types.NamespacedName{Namespace: existing.Namespace, Name: existing.Name}, repaired); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(repaired.Data["value"]), "https://127.0.0.1:16443") {
		t.Fatalf("repaired kubeconfig does not contain relay endpoint: %s", repaired.Data["value"])
	}
}

func TestWorkloadKubeconfigPrefersKamajiServiceEndpoint(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cluster := &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "forge-acme", Name: "training"}}
	admin := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.Name + "-admin-kubeconfig"}, Data: map[string][]byte{"admin.svc": []byte("service-kubeconfig")}}
	external := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.Name + "-kubeconfig"}, Data: map[string][]byte{"value": []byte("external-kubeconfig")}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(admin, external).Build()

	raw, err := workloadKubeconfig(ctx, kubeClient, cluster)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "service-kubeconfig" {
		t.Fatalf("selected kubeconfig = %q, want service-scoped credentials", raw)
	}
}

func TestCAPIObjectsAdvertiseLimaHostGateway(t *testing.T) {
	ctx := context.Background()
	cluster := &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "forge-acme", Name: "training"}}
	kubeClient := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	reconciler := &WorkloadClusterReconciler{Client: kubeClient}
	if err := reconciler.ensureKamajiControlPlane(ctx, cluster, 16443, 17443); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.ensureCAPICluster(ctx, cluster, 16443); err != nil {
		t.Fatal(err)
	}

	kcp := object("controlplane.cluster.x-k8s.io", "v1alpha2", "KamajiControlPlane", cluster)
	if err := kubeClient.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, kcp); err != nil {
		t.Fatal(err)
	}
	advertiseAddress, _, err := unstructured.NestedString(kcp.Object, "spec", "network", "advertiseAddress")
	if err != nil {
		t.Fatal(err)
	}
	if advertiseAddress != workstationEndpointHost {
		t.Fatalf("Kamaji advertise address = %q, want %q", advertiseAddress, workstationEndpointHost)
	}
	gatewayHostname, _, err := unstructured.NestedString(kcp.Object, "spec", "network", "gateway", "hostname")
	if err != nil {
		t.Fatal(err)
	}
	if gatewayHostname != "host.lima.internal:16443" {
		t.Fatalf("Kamaji gateway hostname = %q, want host.lima.internal:16443", gatewayHostname)
	}

	capiCluster := object("cluster.x-k8s.io", "v1beta2", "Cluster", cluster)
	if err := kubeClient.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, capiCluster); err != nil {
		t.Fatal(err)
	}
	endpointHost, _, err := unstructured.NestedString(capiCluster.Object, "spec", "controlPlaneEndpoint", "host")
	if err != nil {
		t.Fatal(err)
	}
	if endpointHost != workstationEndpointHost {
		t.Fatalf("CAPI endpoint host = %q, want %q", endpointHost, workstationEndpointHost)
	}
}

func validKubeconfig() []byte {
	return []byte(`apiVersion: v1
kind: Config
clusters:
- name: workload
  cluster:
    server: https://10.0.0.1:6443
contexts:
- name: workload
  context:
    cluster: workload
    user: admin
current-context: workload
users:
- name: admin
  user:
    token: test
`)
}

func TestWorkloadAPINotReadyKeepsClusterProgressing(t *testing.T) {
	ctx := context.Background()
	scheme := testScheme(t)
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cluster := &forgev1alpha1.WorkloadCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "forge-acme", Name: "training", Generation: 1},
		Spec:       forgev1alpha1.WorkloadClusterSpec{TenantRef: "acme"},
	}
	hostEndpoint := existingObject("infrastructure.cluster.x-k8s.io", "v1alpha1", "HostEndpoint", cluster, map[string]any{
		"ports": []any{map[string]any{"name": "kube-apiserver", "listenPort": int64(16443)}},
	})
	hostEndpoint.Object["status"] = map[string]any{"ready": true}
	objects := []runtime.Object{
		cluster,
		existingObject("infrastructure.cluster.x-k8s.io", "v1alpha1", "ForgeCluster", cluster, map[string]any{}),
		existingObject("controlplane.cluster.x-k8s.io", "v1alpha2", "KamajiControlPlane", cluster, map[string]any{}),
		existingObject("cluster.x-k8s.io", "v1beta2", "Cluster", cluster, map[string]any{}),
		hostEndpoint,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cluster.Namespace, Name: cluster.Name + "-forge-admin-kubeconfig"}, Data: map[string][]byte{"value": validKubeconfig()}},
	}

	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...).WithStatusSubresource(cluster).Build()
	reconciler := &WorkloadClusterReconciler{Client: kubeClient, Config: Config{WorkloadClusterBackend: "capi"}}
	result, err := reconciler.reconcileCAPI(ctx, cluster)
	if err != nil {
		t.Fatalf("reconcile returned a transient workload API error: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("reconcile did not schedule a retry")
	}
	updated := &forgev1alpha1.WorkloadCluster{}
	if err := kubeClient.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != forgev1alpha1.PhaseProgressing {
		t.Fatalf("phase = %q, want %q", updated.Status.Phase, forgev1alpha1.PhaseProgressing)
	}
	if len(updated.Status.Conditions) != 1 || updated.Status.Conditions[0].Reason != "WorkloadAPIProgressing" {
		t.Fatalf("conditions = %#v, want WorkloadAPIProgressing", updated.Status.Conditions)
	}
}

func existingObject(group, version, kind string, cluster *forgev1alpha1.WorkloadCluster, spec map[string]any) *unstructured.Unstructured {
	obj := object(group, version, kind, cluster)
	obj.Object["spec"] = spec
	return obj
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}
