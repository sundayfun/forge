package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"testing"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestManagerPersistsPKIAndIssuesUIDBoundNodeCertificate(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "forge-host-provider", Namespace: "forge-system"}, Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.20"}}}}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(service).Build()
	manager := NewManager(kubeClient, service.Namespace, service.Name)
	if err := manager.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	if err := kubeClient.Get(t.Context(), clientKey(service.Namespace, agentv1.PKISecretName), secret); err != nil {
		t.Fatal(err)
	}
	if len(secret.Data[agentv1.SecretKeyCAKey]) == 0 || len(manager.CA()) == 0 {
		t.Fatal("PKI was not persisted")
	}
	server, err := manager.Certificate(nil)
	if err != nil || len(server.Certificate) == 0 {
		t.Fatalf("server certificate unavailable: %v", err)
	}
	leaf, _ := x509.ParseCertificate(server.Certificate[0])
	if err := leaf.VerifyHostname("192.0.2.20"); err != nil {
		t.Fatalf("server certificate lacks load balancer address: %v", err)
	}

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csrDER, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "agent"}}, key)
	certPEM, expires, err := manager.SignNodeCSR(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}), "gpu-1", "node-uid")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEM)
	cert, _ := x509.ParseCertificate(block.Bytes)
	if cert.Subject.CommonName != "system:forge-agent:gpu-1" || len(cert.URIs) != 1 || cert.URIs[0].String() != agentv1.NodeURI("node-uid") {
		t.Fatalf("unexpected node identity: %#v", cert)
	}
	if time.Until(expires) < 23*time.Hour {
		t.Fatalf("node certificate lifetime is too short: %v", expires)
	}
}

func clientKey(namespace, name string) client.ObjectKey {
	return client.ObjectKey{Namespace: namespace, Name: name}
}
