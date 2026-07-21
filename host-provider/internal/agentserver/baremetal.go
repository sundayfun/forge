package agentserver

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	"github.com/sundayfun/forge/host-provider/internal/pki"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apiMeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const maxAgentRequestBytes = 1 << 20

type BareMetalServer struct {
	Client    client.Client
	Address   string
	Namespace string
	PKI       *pki.Manager
}

func NewBareMetal(c client.Client, address, namespace string, authority *pki.Manager) *BareMetalServer {
	return &BareMetalServer{Client: c, Address: address, Namespace: namespace, PKI: authority}
}

func (s *BareMetalServer) Start(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/v1/enroll", s.enroll)
	mux.HandleFunc("/v1/certificates/renew", s.renew)
	mux.HandleFunc("/v1/sync", s.sync)
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12, GetCertificate: s.PKI.Certificate,
		ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: s.PKI.ClientCAPool(),
	}
	server := &http.Server{Addr: s.Address, Handler: mux, TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	listener, err := tls.Listen("tcp", s.Address, tlsConfig)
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

func (s *BareMetalServer) enroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body agentv1.EnrollRequest
	if !decodeAgent(w, r, &body) {
		return
	}
	node := &forgev1alpha1.GPUNode{}
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: body.NodeName}, node); err != nil || string(node.UID) != body.NodeUID {
		http.Error(w, "invalid enrollment", http.StatusUnauthorized)
		return
	}
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: s.Namespace, Name: agentv1.EnrollmentSecretName(body.NodeUID)}
	if err := s.Client.Get(r.Context(), key, secret); err != nil {
		http.Error(w, "invalid enrollment", http.StatusUnauthorized)
		return
	}
	expires, err := time.Parse(time.RFC3339Nano, string(secret.Data[agentv1.SecretKeyExpiresAt]))
	hash := sha256.Sum256([]byte(body.Token))
	want, decodeErr := hex.DecodeString(string(secret.Data[agentv1.SecretKeyTokenHash]))
	validHash := decodeErr == nil && len(want) == len(hash) && subtle.ConstantTimeCompare(want, hash[:]) == 1
	if err != nil || time.Now().After(expires) || !validHash || string(secret.Data[agentv1.SecretKeyNodeName]) != body.NodeName || string(secret.Data[agentv1.SecretKeyNodeUID]) != body.NodeUID {
		http.Error(w, "invalid enrollment", http.StatusUnauthorized)
		return
	}
	uid, resourceVersion := secret.UID, secret.ResourceVersion
	if err := s.Client.Delete(r.Context(), secret, client.Preconditions{UID: &uid, ResourceVersion: &resourceVersion}); err != nil {
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			http.Error(w, "invalid enrollment", http.StatusUnauthorized)
			return
		}
		http.Error(w, "consume enrollment", http.StatusInternalServerError)
		return
	}
	cert, certExpires, err := s.PKI.SignNodeCSR([]byte(body.CSRPEM), node.Name, string(node.UID))
	if err != nil {
		http.Error(w, "invalid certificate request", http.StatusBadRequest)
		return
	}
	writeAgentJSON(w, http.StatusCreated, agentv1.CertificateResponse{CertificatePEM: string(cert), ExpiresAt: certExpires})
}

func (s *BareMetalServer) renew(w http.ResponseWriter, r *http.Request) {
	node, ok := s.authenticatedNode(w, r)
	if !ok {
		return
	}
	var body agentv1.RenewRequest
	if !decodeAgent(w, r, &body) {
		return
	}
	cert, expires, err := s.PKI.SignNodeCSR([]byte(body.CSRPEM), node.Name, string(node.UID))
	if err != nil {
		http.Error(w, "invalid certificate request", http.StatusBadRequest)
		return
	}
	writeAgentJSON(w, http.StatusOK, agentv1.CertificateResponse{CertificatePEM: string(cert), ExpiresAt: expires})
}

func (s *BareMetalServer) sync(w http.ResponseWriter, r *http.Request) {
	node, ok := s.authenticatedNode(w, r)
	if !ok {
		return
	}
	var body agentv1.SyncRequest
	if !decodeAgent(w, r, &body) {
		return
	}
	before := node.DeepCopy()
	now := metav1.Now()
	node.Status.CPU = body.Inventory.CPU
	node.Status.Memory = body.Inventory.Memory
	node.Status.Disks = append([]forgev1alpha1.NodeDiskInventory(nil), body.Inventory.Disks...)
	node.Status.OS = body.Inventory.OS
	node.Status.Addresses = append([]forgev1alpha1.NodeAddress(nil), body.Inventory.Addresses...)
	node.Status.NVIDIAGPU = body.Inventory.NVIDIAGPU
	node.Status.MachineID = body.Inventory.MachineID
	node.Status.Runtime = body.Inventory.Runtime
	node.Status.AgentVersion = body.AgentVersion
	node.Status.LastHeartbeatTime = &now
	duplicateMachineID, err := s.hasDuplicateMachineID(r.Context(), node.Name, body.Inventory.MachineID)
	if err != nil {
		http.Error(w, "validate node identity", http.StatusInternalServerError)
		return
	}
	if duplicateMachineID {
		node.Status.Phase = forgev1alpha1.NodePhaseQuarantined
		apiMeta.SetStatusCondition(&node.Status.Conditions, metav1.Condition{Type: forgev1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "DuplicateMachineID", Message: "another GPUNode reports the same /etc/machine-id; cleanly re-enroll one clone with --regenerate-machine-id", ObservedGeneration: node.Generation})
	} else if node.Status.Assignment == nil && (node.Status.Phase == "" || node.Status.Phase == forgev1alpha1.NodePhasePending) {
		if validInventory(body.Inventory) {
			node.Status.Phase = forgev1alpha1.NodePhaseFree
		}
	}
	if body.Operation != nil && node.Status.ActiveOperation != nil && body.Operation.ID == node.Status.ActiveOperation.ID {
		node.Status.ActiveOperation.State = body.Operation.State
		node.Status.ActiveOperation.Message = truncate(body.Operation.Message, 2048)
		node.Status.ActiveOperation.LastUpdatedTime = &now
	}
	if err := s.Client.Status().Patch(r.Context(), node, client.MergeFrom(before)); err != nil {
		http.Error(w, "update node status", http.StatusInternalServerError)
		return
	}
	response := agentv1.SyncResponse{}
	if node.Status.Assignment != nil && node.Status.ActiveOperation != nil && node.Status.ActiveOperation.State != forgev1alpha1.NodeOperationSucceeded && node.Status.ActiveOperation.State != forgev1alpha1.NodeOperationFailed {
		operation := &agentv1.DesiredOperation{ID: node.Status.ActiveOperation.ID, Type: node.Status.ActiveOperation.Type, ProviderID: "forge://baremetal/" + node.Name}
		if operation.Type == forgev1alpha1.NodeOperationJoin {
			assignment := node.Status.Assignment
			provision := &infrav1.HostProvision{}
			if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: assignment.Namespace, Name: assignment.HostProvisionRef}, provision); err == nil && (assignment.HostProvisionUID == "" || assignment.HostProvisionUID == string(provision.UID)) {
				secret := &corev1.Secret{}
				if err := s.Client.Get(r.Context(), types.NamespacedName{Namespace: provision.Namespace, Name: provision.Spec.BootstrapSecretRef.Name}, secret); err == nil {
					operation.BootstrapData = string(secret.Data["value"])
				}
			}
		}
		response.Operation = operation
	}
	w.Header().Set("Cache-Control", "no-store")
	writeAgentJSON(w, http.StatusOK, response)
}

func (s *BareMetalServer) hasDuplicateMachineID(ctx context.Context, nodeName, machineID string) (bool, error) {
	if strings.TrimSpace(machineID) == "" {
		return false, nil
	}
	nodes := &forgev1alpha1.GPUNodeList{}
	if err := s.Client.List(ctx, nodes); err != nil {
		return false, err
	}
	for i := range nodes.Items {
		other := &nodes.Items[i]
		if other.Name != nodeName && other.Status.MachineID == machineID {
			return true, nil
		}
	}
	return false, nil
}

func (s *BareMetalServer) authenticatedNode(w http.ResponseWriter, r *http.Request) (*forgev1alpha1.GPUNode, bool) {
	if r.Method != http.MethodPost || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		http.Error(w, "client certificate required", http.StatusUnauthorized)
		return nil, false
	}
	cert := r.TLS.VerifiedChains[0][0]
	const prefix = "system:forge-agent:"
	if !strings.HasPrefix(cert.Subject.CommonName, prefix) || len(cert.URIs) != 1 {
		http.Error(w, "invalid client identity", http.StatusUnauthorized)
		return nil, false
	}
	name := strings.TrimPrefix(cert.Subject.CommonName, prefix)
	node := &forgev1alpha1.GPUNode{}
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: name}, node); err != nil || cert.URIs[0].String() != agentv1.NodeURI(string(node.UID)) {
		http.Error(w, "invalid client identity", http.StatusUnauthorized)
		return nil, false
	}
	return node, true
}

func validInventory(inventory agentv1.Inventory) bool {
	return inventory.CPU.Cores > 0 && inventory.Memory != "" && len(inventory.Disks) > 0 && inventory.OS.Name != "" && inventory.NVIDIAGPU.Count > 0 && inventory.NVIDIAGPU.Model != "" && int(inventory.NVIDIAGPU.Count) <= len(inventory.NVIDIAGPU.UUIDs)
}

func decodeAgent(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

func writeAgentJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return fmt.Sprintf("%s…", value[:limit-3])
}
