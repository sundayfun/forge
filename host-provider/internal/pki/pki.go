package pki

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"sync"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	caLifetime        = 5 * 365 * 24 * time.Hour
	serverLifetime    = 90 * 24 * time.Hour
	nodeLifetime      = 24 * time.Hour
	serverRenewBefore = 30 * 24 * time.Hour
)

type Manager struct {
	client    client.Client
	namespace string
	service   string

	mu     sync.RWMutex
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	caPEM  []byte
	server *tls.Certificate
}

func NewManager(c client.Client, namespace, service string) *Manager {
	return &Manager{client: c, namespace: namespace, service: service}
}

func (m *Manager) Ensure(ctx context.Context) error {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: m.namespace, Name: agentv1.PKISecretName}
	err := m.client.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		created, createErr := m.newSecret(ctx)
		if createErr != nil {
			return createErr
		}
		secret = created
	} else if err != nil {
		return err
	}
	caCert, caKey, err := parseCA(secret.Data[agentv1.SecretKeyCACert], secret.Data[agentv1.SecretKeyCAKey])
	if err != nil {
		return err
	}
	names, ips, err := m.serviceNames(ctx)
	if err != nil {
		return err
	}
	serverCert, renew := parseServer(secret.Data[agentv1.SecretKeyTLSCert], secret.Data[agentv1.SecretKeyTLSKey], names, ips)
	if renew {
		certPEM, keyPEM, cert, issueErr := issueServer(caCert, caKey, names, ips)
		if issueErr != nil {
			return issueErr
		}
		before := secret.DeepCopy()
		secret.Data[agentv1.SecretKeyTLSCert] = certPEM
		secret.Data[agentv1.SecretKeyTLSKey] = keyPEM
		if err := m.client.Patch(ctx, secret, client.MergeFrom(before)); err != nil {
			return err
		}
		serverCert = &cert
	}
	m.mu.Lock()
	m.caCert, m.caKey = caCert, caKey
	m.caPEM = append([]byte(nil), secret.Data[agentv1.SecretKeyCACert]...)
	m.server = serverCert
	m.mu.Unlock()
	return nil
}

func (m *Manager) Start(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = m.Ensure(ctx)
		}
	}
}

func (m *Manager) Certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.server == nil {
		return nil, fmt.Errorf("host provider PKI is not ready")
	}
	return m.server, nil
}

func (m *Manager) CA() []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]byte(nil), m.caPEM...)
}

func (m *Manager) SignNodeCSR(csrPEM []byte, nodeName, nodeUID string) ([]byte, time.Time, error) {
	block, _ := pem.Decode(csrPEM)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, time.Time{}, fmt.Errorf("CSR must be PEM encoded")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return nil, time.Time{}, fmt.Errorf("invalid CSR")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.caCert == nil || m.caKey == nil {
		return nil, time.Time{}, fmt.Errorf("host provider PKI is not ready")
	}
	now := time.Now().UTC()
	expires := now.Add(nodeLifetime)
	uri, _ := url.Parse(agentv1.NodeURI(nodeUID))
	template := &x509.Certificate{
		SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "system:forge-agent:" + nodeName},
		NotBefore: now.Add(-time.Minute), NotAfter: expires,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs: []*url.URL{uri},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, m.caCert, csr.PublicKey, m.caKey)
	if err != nil {
		return nil, time.Time{}, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), expires, nil
}

func (m *Manager) ClientCAPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(m.CA())
	return pool
}

func (m *Manager) newSecret(ctx context.Context) (*corev1.Secret, error) {
	caPEM, keyPEM, caCert, caKey, err := issueCA()
	if err != nil {
		return nil, err
	}
	names, ips, err := m.serviceNames(ctx)
	if err != nil {
		return nil, err
	}
	serverPEM, serverKey, _, err := issueServer(caCert, caKey, names, ips)
	if err != nil {
		return nil, err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: agentv1.PKISecretName, Namespace: m.namespace},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			agentv1.SecretKeyCACert: caPEM, agentv1.SecretKeyCAKey: keyPEM,
			agentv1.SecretKeyTLSCert: serverPEM, agentv1.SecretKeyTLSKey: serverKey,
		},
	}
	if err := m.client.Create(ctx, secret); err != nil {
		if apierrors.IsAlreadyExists(err) {
			if getErr := m.client.Get(ctx, client.ObjectKeyFromObject(secret), secret); getErr != nil {
				return nil, getErr
			}
			return secret, nil
		}
		return nil, err
	}
	return secret, nil
}

func (m *Manager) serviceNames(ctx context.Context) ([]string, []net.IP, error) {
	names := []string{m.service, m.service + "." + m.namespace, m.service + "." + m.namespace + ".svc", m.service + "." + m.namespace + ".svc.cluster.local", "localhost"}
	ips := []net.IP{net.ParseIP("127.0.0.1")}
	service := &corev1.Service{}
	if err := m.client.Get(ctx, types.NamespacedName{Namespace: m.namespace, Name: m.service}, service); err != nil && !apierrors.IsNotFound(err) {
		return nil, nil, err
	}
	for _, ingress := range service.Status.LoadBalancer.Ingress {
		if ingress.Hostname != "" {
			names = append(names, ingress.Hostname)
		}
		if ip := net.ParseIP(ingress.IP); ip != nil {
			ips = append(ips, ip)
		}
	}
	return names, ips, nil
}

func issueCA() ([]byte, []byte, *x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "forge-host-agent-ca"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(caLifetime), KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), cert, key, nil
}

func issueServer(ca *x509.Certificate, caKey *ecdsa.PrivateKey, names []string, ips []net.IP) ([]byte, []byte, tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, tls.Certificate{}, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{SerialNumber: randomSerial(), Subject: pkix.Name{CommonName: "forge-host-provider"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(serverLifetime), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: names, IPAddresses: ips}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, tls.Certificate{}, err
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	return certPEM, keyPEM, cert, err
}

func parseCA(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certBlock, _ := pem.Decode(certPEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certBlock == nil || keyBlock == nil {
		return nil, nil, fmt.Errorf("invalid host provider CA secret")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("host provider CA key is not ECDSA")
	}
	return cert, key, nil
}

func parseServer(certPEM, keyPEM []byte, names []string, ips []net.IP) (*tls.Certificate, bool) {
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil || len(cert.Certificate) == 0 {
		return nil, true
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || time.Until(leaf.NotAfter) < serverRenewBefore {
		return nil, true
	}
	for _, name := range names {
		if leaf.VerifyHostname(name) != nil {
			return nil, true
		}
	}
	for _, ip := range ips {
		if leaf.VerifyHostname(ip.String()) != nil {
			return nil, true
		}
	}
	cert.Leaf = leaf
	return &cert, false
}

func randomSerial() *big.Int {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return big.NewInt(time.Now().UnixNano())
	}
	return serial
}
