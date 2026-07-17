package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	endpoint := strings.TrimSuffix(os.Getenv("FORGE_AGENT_ENDPOINT"), "/")
	token := os.Getenv("FORGE_AGENT_TOKEN")
	provision := os.Getenv("FORGE_HOST_PROVISION")
	if endpoint == "" || token == "" || provision == "" {
		fmt.Fprintln(os.Stderr, "FORGE_AGENT_ENDPOINT, FORGE_AGENT_TOKEN, and FORGE_HOST_PROVISION are required")
		os.Exit(2)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caPath := os.Getenv("FORGE_AGENT_CA"); caPath != "" {
		raw, err := os.ReadFile(caPath)
		if err != nil || !pool.AppendCertsFromPEM(raw) {
			fmt.Fprintln(os.Stderr, "load host provider CA")
			os.Exit(2)
		}
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		if err := send(ctx, client, endpoint, token, provision); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func send(ctx context.Context, client *http.Client, endpoint, token, provision string) error {
	payload, _ := json.Marshal(map[string]string{"provision": provision})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/heartbeat", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("heartbeat returned %s", response.Status)
	}
	return nil
}
