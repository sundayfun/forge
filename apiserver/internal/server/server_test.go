package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	forgev1alpha1 "github.com/sunday/forge/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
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

func newTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := forgev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return New(fake.NewClientBuilder().WithScheme(scheme).Build(), cfg)
}
