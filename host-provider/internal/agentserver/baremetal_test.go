package agentserver

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	"github.com/sundayfun/forge/host-provider/internal/pki"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEnrollmentIsOneTimeAndSyncUsesUIDBoundMTLSIdentity(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, forgev1alpha1.AddToScheme, infrav1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "forge-host-provider", Namespace: "forge-system"}}
	node := &forgev1alpha1.GPUNode{ObjectMeta: metav1.ObjectMeta{Name: "gpu-1", UID: types.UID("node-uid")}, Spec: forgev1alpha1.GPUNodeSpec{Address: "192.0.2.10"}}
	token := "single-use-token"
	hash := sha256.Sum256([]byte(token))
	enrollment := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: agentv1.EnrollmentSecretName(string(node.UID)), Namespace: service.Namespace, UID: types.UID("enrollment-uid"), ResourceVersion: "1"},
		Type:       corev1.SecretType(agentv1.EnrollmentSecretType),
		Data: map[string][]byte{
			agentv1.SecretKeyTokenHash: []byte(hex.EncodeToString(hash[:])), agentv1.SecretKeyNodeName: []byte(node.Name), agentv1.SecretKeyNodeUID: []byte(node.UID), agentv1.SecretKeyExpiresAt: []byte(time.Now().Add(time.Minute).Format(time.RFC3339Nano)),
		},
	}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(service, node, enrollment).WithStatusSubresource(node).Build()
	authority := pki.NewManager(kubeClient, service.Namespace, service.Name)
	if err := authority.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	server := NewBareMetal(kubeClient, ":0", service.Namespace, authority)
	key, csr := testCSR(t, node.Name)
	body := agentv1.EnrollRequest{NodeName: node.Name, NodeUID: string(node.UID), Token: token, CSRPEM: string(csr)}
	payload, _ := json.Marshal(body)
	response := httptest.NewRecorder()
	server.enroll(response, httptest.NewRequest(http.MethodPost, "/v1/enroll", bytes.NewReader(payload)))
	if response.Code != http.StatusCreated {
		t.Fatalf("enroll status = %d: %s", response.Code, response.Body.String())
	}
	var certificateResponse agentv1.CertificateResponse
	if err := json.Unmarshal(response.Body.Bytes(), &certificateResponse); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	server.enroll(response, httptest.NewRequest(http.MethodPost, "/v1/enroll", bytes.NewReader(payload)))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("reused enrollment status = %d", response.Code)
	}
	block, _ := pem.Decode([]byte(certificateResponse.CertificatePEM))
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tls.X509KeyPair([]byte(certificateResponse.CertificatePEM), pemKey(t, key)); err != nil {
		t.Fatal(err)
	}
	syncBody := agentv1.SyncRequest{AgentVersion: "test", Inventory: agentv1.Inventory{
		CPU: forgev1alpha1.NodeCPUInventory{Architecture: "amd64", Cores: 16}, Memory: "64Gi", Disks: []forgev1alpha1.NodeDiskInventory{{Name: "sda", Capacity: "1Ti"}},
		OS: forgev1alpha1.NodeOSInventory{Name: "Ubuntu", Version: "24.04"}, NVIDIAGPU: forgev1alpha1.NVIDIAInventory{Model: "NVIDIA A100", Count: 1, UUIDs: []string{"GPU-1"}},
	}}
	payload, _ = json.Marshal(syncBody)
	request := httptest.NewRequest(http.MethodPost, "/v1/sync", bytes.NewReader(payload))
	request.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{certificate}}}
	response = httptest.NewRecorder()
	server.sync(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("sync status = %d: %s", response.Code, response.Body.String())
	}
	updated := &forgev1alpha1.GPUNode{}
	if err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(node), updated); err != nil {
		t.Fatal(err)
	}
	if updated.Status.Phase != forgev1alpha1.NodePhaseFree || updated.Status.LastHeartbeatTime == nil || updated.Status.AgentVersion != "test" {
		t.Fatalf("sync did not publish healthy inventory: %#v", updated.Status)
	}
}

func testCSR(t *testing.T, name string) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: name}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func pemKey(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}
