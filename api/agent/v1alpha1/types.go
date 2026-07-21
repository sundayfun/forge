// Package v1alpha1 defines the versioned wire protocol between a Forge
// bare-metal host agent and the host provider.
package v1alpha1

import (
	"fmt"
	"strings"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
)

const (
	APIVersion = "agent.forge.sunday.fun/v1alpha1"

	EnrollmentKind        = "HostEnrollment"
	PKISecretName         = "forge-host-agent-pki"
	EnrollmentSecretType  = "forge.sunday.fun/host-enrollment"
	ForceDetachAnnotation = "forge.sunday.fun/force-detach"
)

const (
	SecretKeyTokenHash = "tokenHash"
	SecretKeyNodeName  = "nodeName"
	SecretKeyNodeUID   = "nodeUID"
	SecretKeyExpiresAt = "expiresAt"
	SecretKeyCACert    = "ca.crt"
	SecretKeyCAKey     = "ca.key"
	SecretKeyTLSCert   = "tls.crt"
	SecretKeyTLSKey    = "tls.key"
)

func EnrollmentSecretName(nodeUID string) string {
	return "forge-enrollment-" + strings.ToLower(strings.ReplaceAll(nodeUID, "_", "-"))
}

func NodeURI(nodeUID string) string {
	return fmt.Sprintf("spiffe://forge.sunday.fun/gpu-node/%s", nodeUID)
}

// EnrollmentBundle is written once by the Forge CLI and consumed by the
// enrollment playbook. BootstrapToken is intentionally never stored verbatim
// by the control plane.
type EnrollmentBundle struct {
	APIVersion     string    `json:"apiVersion"`
	Kind           string    `json:"kind"`
	NodeName       string    `json:"nodeName"`
	NodeUID        string    `json:"nodeUID"`
	Address        string    `json:"address"`
	AgentEndpoint  string    `json:"agentEndpoint"`
	CACertificate  string    `json:"caCertificate"`
	BootstrapToken string    `json:"bootstrapToken"`
	ExpiresAt      time.Time `json:"expiresAt"`
}

type EnrollRequest struct {
	NodeName string `json:"nodeName"`
	NodeUID  string `json:"nodeUID"`
	Token    string `json:"token"`
	CSRPEM   string `json:"csrPEM"`
}

type CertificateResponse struct {
	CertificatePEM string    `json:"certificatePEM"`
	ExpiresAt      time.Time `json:"expiresAt"`
}

type RenewRequest struct {
	CSRPEM string `json:"csrPEM"`
}

type Inventory struct {
	CPU       forgev1alpha1.NodeCPUInventory     `json:"cpu"`
	Memory    string                             `json:"memory"`
	Disks     []forgev1alpha1.NodeDiskInventory  `json:"disks,omitempty"`
	OS        forgev1alpha1.NodeOSInventory      `json:"os"`
	Addresses []forgev1alpha1.NodeAddress        `json:"addresses,omitempty"`
	NVIDIAGPU forgev1alpha1.NVIDIAInventory      `json:"nvidiaGPU"`
	MachineID string                             `json:"machineID,omitempty"`
	Runtime   forgev1alpha1.NodeRuntimeInventory `json:"runtime,omitempty"`
}

type OperationReport struct {
	ID      string                           `json:"id"`
	Type    forgev1alpha1.NodeOperationType  `json:"type"`
	State   forgev1alpha1.NodeOperationState `json:"state"`
	Message string                           `json:"message,omitempty"`
}

type SyncRequest struct {
	AgentVersion string           `json:"agentVersion"`
	Inventory    Inventory        `json:"inventory"`
	Operation    *OperationReport `json:"operation,omitempty"`
}

type DesiredOperation struct {
	ID            string                          `json:"id"`
	Type          forgev1alpha1.NodeOperationType `json:"type"`
	ProviderID    string                          `json:"providerID,omitempty"`
	BootstrapData string                          `json:"bootstrapData,omitempty"`
}

type SyncResponse struct {
	Operation *DesiredOperation `json:"operation,omitempty"`
}
