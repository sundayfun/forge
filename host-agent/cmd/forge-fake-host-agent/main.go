// forge-fake-host-agent is used only by the kind bare-metal lifecycle test. It
// exercises enrollment and mTLS sync while acknowledging host operations
// without mutating the machine on which the test runs.
package main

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
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
)

func main() {
	var bundlePath string
	flag.StringVar(&bundlePath, "bundle", "", "enrollment bundle path")
	flag.Parse()
	if bundlePath == "" {
		fmt.Fprintln(os.Stderr, "--bundle is required")
		os.Exit(2)
	}
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		fatal(err)
	}
	var bundle agentv1.EnrollmentBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csrDER, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "system:forge-agent:" + bundle.NodeName}}, key)
	csr := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(bundle.CACertificate)) {
		fatal(fmt.Errorf("invalid enrollment CA"))
	}
	bootstrapClient := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	var certificate agentv1.CertificateResponse
	if err := post(context.Background(), bootstrapClient, bundle.AgentEndpoint+"/v1/enroll", agentv1.EnrollRequest{NodeName: bundle.NodeName, NodeUID: bundle.NodeUID, Token: bundle.BootstrapToken, CSRPEM: string(csr)}, &certificate); err != nil {
		fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	tlsCertificate, err := tls.X509KeyPair([]byte(certificate.CertificatePEM), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{tlsCertificate}, MinVersion: tls.VersionTLS12}}}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var report *agentv1.OperationReport
	for {
		request := agentv1.SyncRequest{AgentVersion: "kind-simulator", Inventory: agentv1.Inventory{
			CPU: forgev1alpha1.NodeCPUInventory{Architecture: "amd64", Model: "simulated", Cores: 32}, Memory: "128Gi",
			Disks: []forgev1alpha1.NodeDiskInventory{{Name: "sim", Capacity: "1Ti"}}, OS: forgev1alpha1.NodeOSInventory{Name: "Linux", Version: "simulated", Kernel: "simulated"},
			Addresses: []forgev1alpha1.NodeAddress{{Type: "InternalIP", Address: "192.0.2.10"}}, NVIDIAGPU: forgev1alpha1.NVIDIAInventory{Model: "NVIDIA A100", Count: 1, UUIDs: []string{"GPU-SIMULATED"}},
		}, Operation: report}
		var response agentv1.SyncResponse
		if err := post(ctx, client, bundle.AgentEndpoint+"/v1/sync", request, &response); err != nil {
			fmt.Fprintln(os.Stderr, err)
		} else if response.Operation != nil && (report == nil || report.ID != response.Operation.ID) {
			report = &agentv1.OperationReport{ID: response.Operation.ID, Type: response.Operation.Type, State: forgev1alpha1.NodeOperationSucceeded, Message: "simulated operation completed"}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func post(ctx context.Context, client *http.Client, endpoint string, value, out any) error {
	payload, _ := json.Marshal(value)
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
		return fmt.Errorf("agent endpoint returned %s", response.Status)
	}
	return json.NewDecoder(response.Body).Decode(out)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
