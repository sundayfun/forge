package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	"github.com/sundayfun/forge/host-agent/internal/inventory"
	"github.com/sundayfun/forge/host-agent/internal/operation"
	"github.com/sundayfun/forge/host-agent/internal/state"
)

var Version = "dev"

type Config struct {
	StateDirectory   string
	EnrollmentBundle string
	HelperBinary     string
	SyncInterval     time.Duration
}

func ConfigFromEnv() Config {
	cfg := Config{StateDirectory: os.Getenv("FORGE_AGENT_STATE_DIR"), EnrollmentBundle: os.Getenv("FORGE_ENROLLMENT_BUNDLE"), HelperBinary: os.Getenv("FORGE_HOST_HELPER"), SyncInterval: 10 * time.Second}
	if cfg.StateDirectory == "" {
		cfg.StateDirectory = "/var/lib/forge-agent"
	}
	if cfg.EnrollmentBundle == "" {
		cfg.EnrollmentBundle = "/etc/forge/enrollment.json"
	}
	if cfg.HelperBinary == "" {
		cfg.HelperBinary = "/usr/local/libexec/forge-host-helper"
	}
	return cfg
}

type Agent struct {
	config Config

	mu        sync.Mutex
	operation *state.Operation
	executing bool
}

func New(cfg Config) *Agent { return &Agent{config: cfg} }

func (a *Agent) Run(ctx context.Context) error {
	if err := state.EnsureDirectory(a.config.StateDirectory); err != nil {
		return err
	}
	identity, err := state.LoadIdentity(a.config.StateDirectory)
	if os.IsNotExist(err) {
		if err := a.enroll(ctx); err != nil {
			return err
		}
		identity, err = state.LoadIdentity(a.config.StateDirectory)
	}
	if err != nil {
		return err
	}
	a.operation, err = state.LoadOperation(a.config.StateDirectory)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(a.config.SyncInterval)
	defer ticker.Stop()
	for {
		if err := a.sync(ctx, identity); err != nil {
			fmt.Fprintln(os.Stderr, "host sync failed:", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (a *Agent) enroll(ctx context.Context) error {
	raw, err := os.ReadFile(a.config.EnrollmentBundle)
	if err != nil {
		return fmt.Errorf("read enrollment bundle: %w", err)
	}
	var bundle agentv1.EnrollmentBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return fmt.Errorf("decode enrollment bundle: %w", err)
	}
	if bundle.NodeName == "" || bundle.NodeUID == "" || bundle.AgentEndpoint == "" || bundle.BootstrapToken == "" || time.Now().After(bundle.ExpiresAt) {
		return fmt.Errorf("enrollment bundle is invalid or expired")
	}
	key, keyPEM, err := generateKey()
	if err != nil {
		return err
	}
	csr, err := createCSR(key, bundle.NodeName)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(bundle.CACertificate)) {
		return fmt.Errorf("enrollment bundle contains an invalid CA")
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	request := agentv1.EnrollRequest{NodeName: bundle.NodeName, NodeUID: bundle.NodeUID, Token: bundle.BootstrapToken, CSRPEM: string(csr)}
	var response agentv1.CertificateResponse
	if err := postJSON(ctx, client, bundle.AgentEndpoint+"/v1/enroll", request, &response); err != nil {
		return err
	}
	if err := state.WriteFile(a.config.StateDirectory, "ca.pem", []byte(bundle.CACertificate)); err != nil {
		return err
	}
	if err := state.WriteFile(a.config.StateDirectory, "tls.key", keyPEM); err != nil {
		return err
	}
	if err := state.WriteFile(a.config.StateDirectory, "tls.crt", []byte(response.CertificatePEM)); err != nil {
		return err
	}
	if err := state.SaveIdentity(a.config.StateDirectory, state.Identity{NodeName: bundle.NodeName, NodeUID: bundle.NodeUID, Endpoint: bundle.AgentEndpoint}); err != nil {
		return err
	}
	if err := os.Remove(a.config.EnrollmentBundle); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove consumed enrollment bundle: %w", err)
	}
	return nil
}

func (a *Agent) sync(ctx context.Context, identity state.Identity) error {
	client, certificate, err := a.client()
	if err != nil {
		return err
	}
	if certificate.Leaf == nil {
		certificate.Leaf, _ = x509.ParseCertificate(certificate.Certificate[0])
	}
	if certificate.Leaf != nil && time.Until(certificate.Leaf.NotAfter) < 8*time.Hour {
		if err := a.renew(ctx, client, identity); err != nil {
			return err
		}
		client, _, err = a.client()
		if err != nil {
			return err
		}
	}
	a.mu.Lock()
	var report *agentv1.OperationReport
	if a.operation != nil {
		copy := a.operation.OperationReport
		report = &copy
	}
	a.mu.Unlock()
	collectCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	request := agentv1.SyncRequest{AgentVersion: Version, Inventory: inventory.Collect(collectCtx), Operation: report}
	var response agentv1.SyncResponse
	if err := postJSON(ctx, client, identity.Endpoint+"/v1/sync", request, &response); err != nil {
		return err
	}
	if response.Operation != nil {
		a.acceptOperation(ctx, *response.Operation)
	}
	return nil
}

func (a *Agent) renew(ctx context.Context, client *http.Client, identity state.Identity) error {
	key, err := loadKey(a.config.StateDirectory)
	if err != nil {
		return err
	}
	csr, err := createCSR(key, identity.NodeName)
	if err != nil {
		return err
	}
	var response agentv1.CertificateResponse
	if err := postJSON(ctx, client, identity.Endpoint+"/v1/certificates/renew", agentv1.RenewRequest{CSRPEM: string(csr)}, &response); err != nil {
		return err
	}
	return state.WriteFile(a.config.StateDirectory, "tls.crt", []byte(response.CertificatePEM))
}

func (a *Agent) acceptOperation(ctx context.Context, desired agentv1.DesiredOperation) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.operation != nil && a.operation.ID == desired.ID {
		if a.executing || a.operation.State == forgev1alpha1.NodeOperationSucceeded || a.operation.State == forgev1alpha1.NodeOperationFailed {
			return
		}
	} else {
		a.operation = &state.Operation{OperationReport: agentv1.OperationReport{ID: desired.ID, Type: desired.Type, State: forgev1alpha1.NodeOperationPending}}
		if err := state.SaveOperation(a.config.StateDirectory, a.operation); err != nil {
			return
		}
	}
	a.executing = true
	go a.execute(ctx, desired)
}

func (a *Agent) execute(ctx context.Context, desired agentv1.DesiredOperation) {
	a.mu.Lock()
	a.operation.State = forgev1alpha1.NodeOperationRunning
	a.operation.Message = "operation running"
	_ = state.SaveOperation(a.config.StateDirectory, a.operation)
	a.mu.Unlock()
	payload, _ := json.Marshal(desired)
	command := exec.CommandContext(ctx, "sudo", "-n", a.config.HelperBinary, "execute")
	command.Stdin = bytes.NewReader(payload)
	output, err := command.Output()
	result := operation.Result{State: forgev1alpha1.NodeOperationFailed, Message: "privileged operation helper failed"}
	if len(output) > 0 {
		_ = json.Unmarshal(output, &result)
	}
	if err != nil && result.State != forgev1alpha1.NodeOperationFailed {
		result.State = forgev1alpha1.NodeOperationFailed
		result.Message = "privileged operation helper failed"
	}
	a.mu.Lock()
	a.operation.State = result.State
	a.operation.Message = result.Message
	a.executing = false
	_ = state.SaveOperation(a.config.StateDirectory, a.operation)
	a.mu.Unlock()
}

func (a *Agent) client() (*http.Client, *tls.Certificate, error) {
	ca, err := state.ReadFile(a.config.StateDirectory, "ca.pem")
	if err != nil {
		return nil, nil, err
	}
	certPEM, err := state.ReadFile(a.config.StateDirectory, "tls.crt")
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := state.ReadFile(a.config.StateDirectory, "tls.key")
	if err != nil {
		return nil, nil, err
	}
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, nil, fmt.Errorf("invalid agent CA")
	}
	tlsConfig := &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: tlsConfig}}, &certificate, nil
}

func postJSON(ctx context.Context, client *http.Client, endpoint string, requestValue, responseValue any) error {
	payload, err := json.Marshal(requestValue)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		return fmt.Errorf("agent endpoint returned %s", response.Status)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(responseValue)
}

func generateKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func loadKey(directory string) (*ecdsa.PrivateKey, error) {
	raw, err := state.ReadFile(directory, "tls.key")
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("invalid private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("private key is not ECDSA")
	}
	return key, nil
}

func createCSR(key *ecdsa.PrivateKey, nodeName string) ([]byte, error) {
	template := &x509.CertificateRequest{Subject: pkix.Name{CommonName: "system:forge-agent:" + nodeName}}
	der, err := x509.CreateCertificateRequest(rand.Reader, template, key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

func IdentityPath(directory string) string { return filepath.Join(directory, "identity.json") }
