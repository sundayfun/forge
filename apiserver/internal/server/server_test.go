package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestHealthDoesNotRequireAuthentication(t *testing.T) {
	srv := newTestServer(t, Config{AuthMode: "static", Token: "secret"})
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("health status = %d, want %d", response.Code, http.StatusOK)
	}
}

func TestTenantCreateIsIdempotent(t *testing.T) {
	srv := newTestServer(t, Config{AuthMode: "disabled"})
	body := []byte(`{"metadata":{"name":"acme"},"spec":{"trainingGPUQuota":1,"inferenceGPUQuota":2}}`)

	request := httptest.NewRequest(http.MethodPost, "/v1/tenants", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "create-acme")
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("first create status = %d, want %d: %s", response.Code, http.StatusAccepted, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/v1/tenants", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", "create-acme")
	response = httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("idempotent create status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}

	var tenant forgev1alpha1.Tenant
	if err := json.Unmarshal(response.Body.Bytes(), &tenant); err != nil {
		t.Fatal(err)
	}
	if tenant.Name != "acme" || tenant.Annotations[idempotencyAnnotation] != "create-acme" {
		t.Fatalf("unexpected tenant: %#v", tenant)
	}
}

func TestStaticAuthenticationRejectsMissingToken(t *testing.T) {
	srv := newTestServer(t, Config{AuthMode: "static", Token: "secret"})
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/tenants", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestClusterNodePoolAndKubeconfigRoutes(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	tenant := &forgev1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "acme"}, Status: forgev1alpha1.TenantStatus{Namespace: "forge-acme"}}
	cluster := &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "forge-acme"}, Spec: forgev1alpha1.WorkloadClusterSpec{TenantRef: tenant.Name, Purpose: forgev1alpha1.PurposeTraining}, Status: forgev1alpha1.WorkloadClusterStatus{KubeconfigSecretRef: "train-forge-admin-kubeconfig"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: cluster.Status.KubeconfigSecretRef, Namespace: cluster.Namespace}, Data: map[string][]byte{"value": []byte("apiVersion: v1\nkind: Config\n")}}
	srv := New(fake.NewClientBuilder().WithScheme(scheme).WithObjects(tenant, cluster, secret).Build(), Config{AuthMode: "disabled"})

	body := []byte(`{"metadata":{"name":"gpu"},"spec":{"hostClassRef":"lima","replicas":1,"resources":{"cpus":2,"memory":"4Gi","disk":"20Gi","architecture":"native"}}}`)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/tenants/acme/clusters/train/node-pools", bytes.NewReader(body)))
	if response.Code != http.StatusAccepted {
		t.Fatalf("node pool create status = %d: %s", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/tenants/acme/clusters/train/kubeconfig", nil))
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || response.Body.String() != string(secret.Data["value"]) {
		t.Fatalf("unexpected kubeconfig response: status=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
}

func TestNodeEnrollmentStoresOnlyTokenHashAndRotates(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	node := &forgev1alpha1.GPUNode{ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", UID: "node-uid"}, Spec: forgev1alpha1.GPUNodeSpec{Address: "192.0.2.10"}}
	pki := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: agentv1.PKISecretName, Namespace: "forge-system"}, Data: map[string][]byte{agentv1.SecretKeyCACert: []byte("test-ca")}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node, pki).Build()
	srv := New(kubeClient, Config{AuthMode: "disabled", AgentPublicEndpoint: "https://agent.example:8443"})

	create := func() agentv1.EnrollmentBundle {
		response := httptest.NewRecorder()
		srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/gpu-nodes/gpu-1/enrollments", nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("enrollment status = %d: %s", response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("enrollment response is cacheable")
		}
		var bundle agentv1.EnrollmentBundle
		if err := json.Unmarshal(response.Body.Bytes(), &bundle); err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	first := create()
	second := create()
	if first.BootstrapToken == second.BootstrapToken || second.NodeUID != string(node.UID) || second.Address != node.Spec.Address {
		t.Fatalf("unexpected enrollment rotation: %#v %#v", first, second)
	}
	secret := &corev1.Secret{}
	if err := kubeClient.Get(t.Context(), client.ObjectKey{Namespace: "forge-system", Name: agentv1.EnrollmentSecretName(string(node.UID))}, secret); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(bytes.Join(mapsValues(secret.Data), nil), []byte(second.BootstrapToken)) {
		t.Fatal("raw enrollment token was persisted")
	}
	hash := sha256.Sum256([]byte(second.BootstrapToken))
	if string(secret.Data[agentv1.SecretKeyTokenHash]) != hex.EncodeToString(hash[:]) {
		t.Fatal("stored enrollment token hash does not match")
	}
	if expires, err := time.Parse(time.RFC3339Nano, string(secret.Data[agentv1.SecretKeyExpiresAt])); err != nil || time.Until(expires) > 31*time.Minute {
		t.Fatalf("unexpected enrollment expiry %v: %v", expires, err)
	}
}

func TestForceDetachRequiresAcknowledgementAndMarksProvision(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	provision := &infrav1.HostProvision{ObjectMeta: metav1.ObjectMeta{Name: "machine-1", Namespace: "forge-acme", UID: "provision-uid", Finalizers: []string{"test"}, DeletionTimestamp: &now}}
	node := &forgev1alpha1.GPUNode{ObjectMeta: metav1.ObjectMeta{Name: "gpu-1"}, Status: forgev1alpha1.GPUNodeStatus{Assignment: &forgev1alpha1.NodeAssignment{Namespace: provision.Namespace, HostProvisionRef: provision.Name, HostProvisionUID: string(provision.UID)}}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(node, provision).Build()
	srv := New(kubeClient, Config{AuthMode: "disabled"})

	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/gpu-nodes/gpu-1/force-detach", bytes.NewReader([]byte(`{"acknowledgeUnsafeReuse":false}`))))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unacknowledged force detach status = %d", response.Code)
	}
	response = httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/gpu-nodes/gpu-1/force-detach", bytes.NewReader([]byte(`{"acknowledgeUnsafeReuse":true}`))))
	if response.Code != http.StatusAccepted {
		t.Fatalf("force detach status = %d: %s", response.Code, response.Body.String())
	}
	updated := &infrav1.HostProvision{}
	if err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(provision), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Annotations[agentv1.ForceDetachAnnotation] != "true" {
		t.Fatal("force detach annotation was not recorded")
	}
}

func mapsValues(values map[string][]byte) [][]byte {
	result := make([][]byte, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

func newTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return New(fake.NewClientBuilder().WithScheme(scheme).Build(), cfg)
}
