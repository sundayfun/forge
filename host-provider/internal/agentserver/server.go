package agentserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	"github.com/sundayfun/forge/host-provider/internal/controllers"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type Server struct {
	Client  client.Client
	Address string
	cert    tls.Certificate
	ca      []byte
}
type heartbeat struct {
	Provision string `json:"provision"`
}

func New(c client.Client, address string) (*Server, error) {
	cert, ca, err := certificate()
	if err != nil {
		return nil, err
	}
	return &Server{Client: c, Address: address, cert: cert, ca: ca}, nil
}
func (s *Server) CA() []byte { return append([]byte(nil), s.ca...) }

func (s *Server) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/v1/heartbeat", s.heartbeat)
	server := &http.Server{Addr: s.Address, Handler: mux, TLSConfig: &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12}, ReadHeaderTimeout: 5 * time.Second}
	listener, err := tls.Listen("tcp", s.Address, server.TLSConfig)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	return server.Serve(listener)
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var body heartbeat
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	parts := strings.SplitN(body.Provision, "/", 2)
	if len(parts) != 2 {
		http.Error(w, "provision must be namespace/name", http.StatusBadRequest)
		return
	}
	provision := &infrav1.HostProvision{}
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: parts[0], Name: parts[1]}, provision); err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	secret := &corev1.Secret{}
	if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: parts[0], Name: provision.Spec.AgentTokenSecretRef.Name}, secret); err != nil {
		http.Error(w, "token unavailable", http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+string(secret.Data["token"]) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := controllers.MarkHeartbeat(r.Context(), s.Client, parts[0], parts[1]); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func certificate() (tls.Certificate, []byte, error) {
	directory := os.Getenv("FORGE_HOST_PROVIDER_PKI_DIR")
	if directory == "" {
		configDirectory, err := os.UserConfigDir()
		if err != nil {
			return tls.Certificate{}, nil, err
		}
		directory = filepath.Join(configDirectory, "forge", "pki")
	}
	certPath := filepath.Join(directory, "host-provider.crt")
	keyPath := filepath.Join(directory, "host-provider.key")
	if certPEM, err := os.ReadFile(certPath); err == nil {
		keyPEM, keyErr := os.ReadFile(keyPath)
		if keyErr != nil {
			return tls.Certificate{}, nil, keyErr
		}
		cert, loadErr := tls.X509KeyPair(certPEM, keyPEM)
		return cert, certPEM, loadErr
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	now := time.Now()
	template := x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "forge-host-provider"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(10 * 365 * 24 * time.Hour), KeyUsage: x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true, DNSNames: []string{"localhost", "host.lima.internal"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.168.104.1")}}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("load host provider certificate: %w", err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return tls.Certificate{}, nil, err
	}
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return tls.Certificate{}, nil, err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, nil, err
	}
	return cert, certPEM, nil
}
