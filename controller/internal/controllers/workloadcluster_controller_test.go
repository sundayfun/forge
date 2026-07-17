package controllers

import (
	"context"
	"strings"
	"testing"

	forgev1alpha1 "github.com/sunday/forge/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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
	raw := []byte(`apiVersion: v1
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
	rewritten, err := rewriteKubeconfig(raw, "https://127.0.0.1:16443")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rewritten), "https://127.0.0.1:16443") {
		t.Fatalf("rewritten kubeconfig does not contain relay endpoint: %s", rewritten)
	}
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}
