package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const idempotencyAnnotation = "forge.sunday.fun/idempotency-key"

type Config struct {
	Address             string
	AuthMode            string
	Token               string
	SystemNamespace     string
	AgentServiceName    string
	AgentPublicEndpoint string
}

func ConfigFromEnv() Config {
	cfg := Config{Address: os.Getenv("FORGE_API_ADDRESS"), AuthMode: strings.ToLower(os.Getenv("FORGE_AUTH_MODE")), Token: os.Getenv("FORGE_API_TOKEN"), SystemNamespace: os.Getenv("FORGE_SYSTEM_NAMESPACE"), AgentServiceName: os.Getenv("FORGE_AGENT_SERVICE_NAME"), AgentPublicEndpoint: os.Getenv("FORGE_AGENT_PUBLIC_ENDPOINT")}
	if cfg.Address == "" {
		cfg.Address = ":8080"
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = "static"
	}
	if cfg.SystemNamespace == "" {
		cfg.SystemNamespace = "forge-system"
	}
	if cfg.AgentServiceName == "" {
		cfg.AgentServiceName = "forge-host-provider"
	}
	return cfg
}

type Server struct {
	client client.Client
	config Config
	router chi.Router
}

func New(kubeClient client.Client, cfg Config) *Server {
	if cfg.SystemNamespace == "" {
		cfg.SystemNamespace = "forge-system"
	}
	if cfg.AgentServiceName == "" {
		cfg.AgentServiceName = "forge-host-provider"
	}
	s := &Server{client: kubeClient, config: cfg, router: chi.NewRouter()}
	s.router.Use(middleware.RequestID, middleware.RealIP, middleware.Recoverer, requestLogger, s.authenticate)
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.router
}

func (s *Server) ListenAndServe() error {
	httpServer := &http.Server{Addr: s.config.Address, Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	slog.Info("Forge API listening", "address", s.config.Address, "authMode", s.config.AuthMode)
	return httpServer.ListenAndServe()
}

func (s *Server) routes() {
	s.router.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.router.Route("/v1", func(r chi.Router) {
		r.Get("/tenants", s.listTenants)
		r.Post("/tenants", s.createTenant)
		r.Get("/tenants/{tenant}", s.getTenant)
		r.Delete("/tenants/{tenant}", s.deleteTenant)
		r.Get("/tenants/{tenant}/clusters", s.listClusters)
		r.Post("/tenants/{tenant}/clusters", s.createCluster)
		r.Get("/tenants/{tenant}/clusters/{cluster}", s.getCluster)
		r.Delete("/tenants/{tenant}/clusters/{cluster}", s.deleteCluster)
		r.Get("/tenants/{tenant}/clusters/{cluster}/kubeconfig", s.getClusterKubeconfig)
		r.Get("/tenants/{tenant}/clusters/{cluster}/node-pools", s.listNodePools)
		r.Post("/tenants/{tenant}/clusters/{cluster}/node-pools", s.createNodePool)
		r.Get("/tenants/{tenant}/clusters/{cluster}/node-pools/{name}", s.getNodePool)
		r.Put("/tenants/{tenant}/clusters/{cluster}/node-pools/{name}/scale", s.scaleNodePool)
		r.Delete("/tenants/{tenant}/clusters/{cluster}/node-pools/{name}", s.deleteNodePool)
		r.Get("/tenants/{tenant}/training-runs", s.listTrainingRuns)
		r.Post("/tenants/{tenant}/training-runs", s.createTrainingRun)
		r.Get("/tenants/{tenant}/training-runs/{name}", s.getTrainingRun)
		r.Delete("/tenants/{tenant}/training-runs/{name}", s.deleteTrainingRun)
		r.Get("/tenants/{tenant}/model-deployments", s.listModels)
		r.Post("/tenants/{tenant}/model-deployments", s.createModel)
		r.Get("/tenants/{tenant}/model-deployments/{name}", s.getModel)
		r.Delete("/tenants/{tenant}/model-deployments/{name}", s.deleteModel)
		r.Get("/inference-profiles", s.listProfiles)
		r.Post("/inference-profiles", s.createProfile)
		r.Get("/inference-profiles/{name}", s.getProfile)
		r.Get("/gpu-nodes", s.listNodes)
		r.Post("/gpu-nodes", s.createNode)
		r.Get("/gpu-nodes/{name}", s.getNode)
		r.Post("/gpu-nodes/{name}/enrollments", s.createNodeEnrollment)
		r.Post("/gpu-nodes/{name}/force-detach", s.forceDetachNode)
	})
}

const enrollmentTTL = 30 * time.Minute

func (s *Server) createNodeEnrollment(w http.ResponseWriter, r *http.Request) {
	node := &forgev1alpha1.GPUNode{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Name: r.PathValue("name")}, node); err != nil {
		writeKubeError(w, err)
		return
	}
	if node.UID == "" {
		writeError(w, http.StatusConflict, "GPU node identity is not ready")
		return
	}
	endpoint, ca, err := s.agentEndpointAndCA(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "generate enrollment token")
		return
	}
	token := hex.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	expires := time.Now().UTC().Add(enrollmentTTL)
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: s.config.SystemNamespace, Name: agentv1.EnrollmentSecretName(string(node.UID))}
	err = s.client.Get(r.Context(), key, secret)
	if apierrors.IsNotFound(err) {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	} else if err != nil {
		writeKubeError(w, err)
		return
	}
	secret.Type = corev1.SecretType(agentv1.EnrollmentSecretType)
	secret.Labels = map[string]string{"forge.sunday.fun/gpu-node": node.Name}
	secret.Data = map[string][]byte{
		agentv1.SecretKeyTokenHash: []byte(hex.EncodeToString(hash[:])),
		agentv1.SecretKeyNodeName:  []byte(node.Name),
		agentv1.SecretKeyNodeUID:   []byte(node.UID),
		agentv1.SecretKeyExpiresAt: []byte(expires.Format(time.RFC3339Nano)),
	}
	if secret.ResourceVersion == "" {
		err = s.client.Create(r.Context(), secret)
	} else {
		err = s.client.Update(r.Context(), secret)
	}
	if err != nil {
		writeKubeError(w, err)
		return
	}
	bundle := agentv1.EnrollmentBundle{APIVersion: agentv1.APIVersion, Kind: agentv1.EnrollmentKind, NodeName: node.Name, NodeUID: string(node.UID), Address: node.Spec.Address, AgentEndpoint: endpoint, CACertificate: string(ca), BootstrapToken: token, ExpiresAt: expires}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, bundle)
}

func (s *Server) agentEndpointAndCA(ctx context.Context) (string, []byte, error) {
	secret := &corev1.Secret{}
	if err := s.client.Get(ctx, types.NamespacedName{Namespace: s.config.SystemNamespace, Name: agentv1.PKISecretName}, secret); err != nil {
		return "", nil, fmt.Errorf("host provider PKI is not ready")
	}
	ca := secret.Data[agentv1.SecretKeyCACert]
	if len(ca) == 0 {
		return "", nil, fmt.Errorf("host provider CA is not ready")
	}
	if s.config.AgentPublicEndpoint != "" {
		return strings.TrimSuffix(s.config.AgentPublicEndpoint, "/"), ca, nil
	}
	service := &corev1.Service{}
	if err := s.client.Get(ctx, types.NamespacedName{Namespace: s.config.SystemNamespace, Name: s.config.AgentServiceName}, service); err != nil {
		return "", nil, fmt.Errorf("host provider service is not ready")
	}
	if len(service.Status.LoadBalancer.Ingress) == 0 {
		return "", nil, fmt.Errorf("host provider load balancer has no address")
	}
	ingress := service.Status.LoadBalancer.Ingress[0]
	host := ingress.Hostname
	if host == "" {
		host = ingress.IP
	}
	if host == "" {
		return "", nil, fmt.Errorf("host provider load balancer has no address")
	}
	port := int32(8443)
	if len(service.Spec.Ports) > 0 && service.Spec.Ports[0].Port != 0 {
		port = service.Spec.Ports[0].Port
	}
	return "https://" + net.JoinHostPort(host, fmt.Sprint(port)), ca, nil
}

func (s *Server) forceDetachNode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AcknowledgeUnsafeReuse bool `json:"acknowledgeUnsafeReuse"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !body.AcknowledgeUnsafeReuse {
		writeError(w, http.StatusBadRequest, "acknowledgeUnsafeReuse must be true")
		return
	}
	node := &forgev1alpha1.GPUNode{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Name: r.PathValue("name")}, node); err != nil {
		writeKubeError(w, err)
		return
	}
	if node.Status.Assignment == nil {
		writeError(w, http.StatusConflict, "GPU node is not assigned")
		return
	}
	assignment := node.Status.Assignment
	provision := &infrav1.HostProvision{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: assignment.Namespace, Name: assignment.HostProvisionRef}, provision); err != nil {
		writeKubeError(w, err)
		return
	}
	if assignment.HostProvisionUID != "" && assignment.HostProvisionUID != string(provision.UID) {
		writeError(w, http.StatusConflict, "GPU node assignment refers to a different HostProvision incarnation")
		return
	}
	cleanupFailed := provision.Status.OperationType == infrav1.HostOperationCleanup && provision.Status.OperationState == infrav1.HostOperationFailed
	if provision.DeletionTimestamp.IsZero() && !cleanupFailed && node.Status.Phase != forgev1alpha1.NodePhaseQuarantined {
		writeError(w, http.StatusConflict, "force detach is only available for blocked deletion or cleanup")
		return
	}
	before := provision.DeepCopy()
	if provision.Annotations == nil {
		provision.Annotations = map[string]string{}
	}
	provision.Annotations[agentv1.ForceDetachAnnotation] = "true"
	if err := s.client.Patch(r.Context(), provision, client.MergeFrom(before)); err != nil {
		writeKubeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "force detach requested", "node": node.Name, "hostProvision": provision.Namespace + "/" + provision.Name})
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || s.config.AuthMode == "disabled" {
			next.ServeHTTP(w, r)
			return
		}
		if s.config.AuthMode != "static" || s.config.Token == "" {
			writeError(w, http.StatusServiceUnavailable, "authentication is not configured")
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+s.config.Token {
			writeError(w, http.StatusUnauthorized, "invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Info("api request", "method", r.Method, "path", r.URL.Path, "duration", time.Since(start))
	})
}

func (s *Server) listTenants(w http.ResponseWriter, r *http.Request) {
	var list forgev1alpha1.TenantList
	s.list(w, r, &list)
}
func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	var list forgev1alpha1.InferenceProfileList
	s.list(w, r, &list)
}
func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	var list forgev1alpha1.GPUNodeList
	s.list(w, r, &list)
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, list client.ObjectList, options ...client.ListOption) {
	if err := s.client.List(r.Context(), list, options...); err != nil {
		writeKubeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) {
	obj := &forgev1alpha1.Tenant{}
	if !decode(w, r, obj) {
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "Tenant"}
	s.create(w, r, obj)
}
func (s *Server) createProfile(w http.ResponseWriter, r *http.Request) {
	obj := &forgev1alpha1.InferenceProfile{}
	if !decode(w, r, obj) {
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "InferenceProfile"}
	s.create(w, r, obj)
}
func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	obj := &forgev1alpha1.GPUNode{}
	if !decode(w, r, obj) {
		return
	}
	if obj.Spec.Address == "" {
		writeError(w, http.StatusBadRequest, "spec.address is required")
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "GPUNode"}
	s.create(w, r, obj)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request, obj client.Object) {
	if obj.GetName() == "" {
		writeError(w, http.StatusBadRequest, "metadata.name is required")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key != "" {
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[idempotencyAnnotation] = key
		obj.SetAnnotations(annotations)
	}
	if err := s.client.Create(r.Context(), obj); err != nil {
		if apierrors.IsAlreadyExists(err) && key != "" {
			existing := obj.DeepCopyObject().(client.Object)
			if getErr := s.client.Get(r.Context(), client.ObjectKeyFromObject(obj), existing); getErr == nil && existing.GetAnnotations()[idempotencyAnnotation] == key {
				writeJSON(w, http.StatusOK, existing)
				return
			}
		}
		writeKubeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, obj)
}

func (s *Server) getTenant(w http.ResponseWriter, r *http.Request) {
	s.get(w, r, types.NamespacedName{Name: r.PathValue("tenant")}, &forgev1alpha1.Tenant{})
}
func (s *Server) getProfile(w http.ResponseWriter, r *http.Request) {
	s.get(w, r, types.NamespacedName{Name: r.PathValue("name")}, &forgev1alpha1.InferenceProfile{})
}
func (s *Server) getNode(w http.ResponseWriter, r *http.Request) {
	s.get(w, r, types.NamespacedName{Name: r.PathValue("name")}, &forgev1alpha1.GPUNode{})
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, key types.NamespacedName, obj client.Object) {
	if err := s.client.Get(r.Context(), key, obj); err != nil {
		writeKubeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, obj)
}

func (s *Server) deleteTenant(w http.ResponseWriter, r *http.Request) {
	s.delete(w, r, &forgev1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: r.PathValue("tenant")}})
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request, obj client.Object) {
	if err := s.client.Delete(r.Context(), obj); err != nil {
		writeKubeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) tenantNamespace(r *http.Request) (string, error) {
	tenant := &forgev1alpha1.Tenant{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Name: r.PathValue("tenant")}, tenant); err != nil {
		return "", err
	}
	if tenant.Status.Namespace != "" {
		return tenant.Status.Namespace, nil
	}
	if tenant.Spec.Namespace != "" {
		return tenant.Spec.Namespace, nil
	}
	return "forge-" + tenant.Name, nil
}

func (s *Server) listClusters(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	var list forgev1alpha1.WorkloadClusterList
	s.list(w, r, &list, client.InNamespace(ns))
}

func (s *Server) createCluster(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	obj := &forgev1alpha1.WorkloadCluster{}
	if !decode(w, r, obj) {
		return
	}
	if obj.Spec.TenantRef != "" && obj.Spec.TenantRef != r.PathValue("tenant") {
		writeError(w, http.StatusBadRequest, "spec.tenantRef must match the tenant in the URL")
		return
	}
	if obj.Spec.Purpose != forgev1alpha1.PurposeTraining && obj.Spec.Purpose != forgev1alpha1.PurposeInference {
		writeError(w, http.StatusBadRequest, "spec.purpose must be Training or Inference")
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "WorkloadCluster"}
	obj.Namespace = ns
	obj.Spec.TenantRef = r.PathValue("tenant")
	s.create(w, r, obj)
}

func (s *Server) getCluster(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	s.get(w, r, types.NamespacedName{Namespace: ns, Name: r.PathValue("cluster")}, &forgev1alpha1.WorkloadCluster{})
}

func (s *Server) deleteCluster(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	s.delete(w, r, &forgev1alpha1.WorkloadCluster{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: r.PathValue("cluster")}})
}

func (s *Server) getClusterKubeconfig(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: r.PathValue("cluster")}, cluster); err != nil {
		writeKubeError(w, err)
		return
	}
	if cluster.Status.KubeconfigSecretRef == "" {
		writeError(w, http.StatusConflict, "workload cluster kubeconfig is not ready")
		return
	}
	secret := &corev1.Secret{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: cluster.Status.KubeconfigSecretRef}, secret); err != nil {
		writeKubeError(w, err)
		return
	}
	raw := secret.Data["value"]
	if len(raw) == 0 {
		raw = secret.Data["kubeconfig"]
	}
	if len(raw) == 0 {
		writeError(w, http.StatusInternalServerError, "kubeconfig secret has no value key")
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", cluster.Name+".kubeconfig"))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) listNodePools(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	var list forgev1alpha1.NodePoolList
	if err := s.client.List(r.Context(), &list, client.InNamespace(ns)); err != nil {
		writeKubeError(w, err)
		return
	}
	filtered := list.DeepCopy()
	filtered.Items = nil
	for i := range list.Items {
		if list.Items[i].Spec.ClusterRef == r.PathValue("cluster") {
			filtered.Items = append(filtered.Items, *list.Items[i].DeepCopy())
		}
	}
	writeJSON(w, http.StatusOK, filtered)
}

func (s *Server) createNodePool(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: r.PathValue("cluster")}, cluster); err != nil {
		writeKubeError(w, err)
		return
	}
	obj := &forgev1alpha1.NodePool{}
	if !decode(w, r, obj) {
		return
	}
	if obj.Spec.ClusterRef != "" && obj.Spec.ClusterRef != cluster.Name {
		writeError(w, http.StatusBadRequest, "spec.clusterRef must match the cluster in the URL")
		return
	}
	if obj.Spec.HostClassRef == "" {
		writeError(w, http.StatusBadRequest, "spec.hostClassRef is required")
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "NodePool"}
	obj.Namespace = ns
	obj.Spec.ClusterRef = cluster.Name
	obj.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(cluster, forgev1alpha1.GroupVersion.WithKind("WorkloadCluster"))}
	s.create(w, r, obj)
}

func (s *Server) getNodePool(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	pool := &forgev1alpha1.NodePool{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: r.PathValue("name")}, pool); err != nil {
		writeKubeError(w, err)
		return
	}
	if pool.Spec.ClusterRef != r.PathValue("cluster") {
		writeError(w, http.StatusNotFound, "node pool does not belong to this workload cluster")
		return
	}
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) scaleNodePool(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	var body struct {
		Replicas int32 `json:"replicas"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Replicas < 0 {
		writeError(w, http.StatusBadRequest, "replicas must be at least zero")
		return
	}
	pool := &forgev1alpha1.NodePool{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: r.PathValue("name")}, pool); err != nil {
		writeKubeError(w, err)
		return
	}
	if pool.Spec.ClusterRef != r.PathValue("cluster") {
		writeError(w, http.StatusNotFound, "node pool does not belong to this workload cluster")
		return
	}
	before := pool.DeepCopy()
	pool.Spec.Replicas = body.Replicas
	if err := s.client.Patch(r.Context(), pool, client.MergeFrom(before)); err != nil {
		writeKubeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, pool)
}

func (s *Server) deleteNodePool(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	pool := &forgev1alpha1.NodePool{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: r.PathValue("name")}, pool); err != nil {
		writeKubeError(w, err)
		return
	}
	if pool.Spec.ClusterRef != r.PathValue("cluster") {
		writeError(w, http.StatusNotFound, "node pool does not belong to this workload cluster")
		return
	}
	s.delete(w, r, pool)
}
func (s *Server) listTrainingRuns(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	var list forgev1alpha1.TrainingRunList
	s.list(w, r, &list, client.InNamespace(ns))
}
func (s *Server) createTrainingRun(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	obj := &forgev1alpha1.TrainingRun{}
	if !decode(w, r, obj) {
		return
	}
	if obj.Spec.ClusterRef == "" {
		writeError(w, http.StatusBadRequest, "spec.clusterRef is required")
		return
	}
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: obj.Spec.ClusterRef}, cluster); err != nil {
		writeKubeError(w, err)
		return
	}
	if cluster.Spec.Purpose != forgev1alpha1.PurposeTraining {
		writeError(w, http.StatusBadRequest, "training runs require a Training workload cluster")
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "TrainingRun"}
	obj.Namespace = ns
	s.create(w, r, obj)
}
func (s *Server) getTrainingRun(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	s.get(w, r, types.NamespacedName{Namespace: ns, Name: r.PathValue("name")}, &forgev1alpha1.TrainingRun{})
}
func (s *Server) deleteTrainingRun(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	s.delete(w, r, &forgev1alpha1.TrainingRun{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: r.PathValue("name")}})
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	var list forgev1alpha1.ModelDeploymentList
	s.list(w, r, &list, client.InNamespace(ns))
}
func (s *Server) createModel(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	obj := &forgev1alpha1.ModelDeployment{}
	if !decode(w, r, obj) {
		return
	}
	if obj.Spec.ClusterRef == "" {
		writeError(w, http.StatusBadRequest, "spec.clusterRef is required")
		return
	}
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := s.client.Get(r.Context(), types.NamespacedName{Namespace: ns, Name: obj.Spec.ClusterRef}, cluster); err != nil {
		writeKubeError(w, err)
		return
	}
	if cluster.Spec.Purpose != forgev1alpha1.PurposeInference {
		writeError(w, http.StatusBadRequest, "model deployments require an Inference workload cluster")
		return
	}
	obj.TypeMeta = metav1.TypeMeta{APIVersion: forgev1alpha1.GroupVersion.String(), Kind: "ModelDeployment"}
	obj.Namespace = ns
	s.create(w, r, obj)
}
func (s *Server) getModel(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	s.get(w, r, types.NamespacedName{Namespace: ns, Name: r.PathValue("name")}, &forgev1alpha1.ModelDeployment{})
}
func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	ns, err := s.tenantNamespace(r)
	if err != nil {
		writeKubeError(w, err)
		return
	}
	s.delete(w, r, &forgev1alpha1.ModelDeployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: r.PathValue("name")}})
}

func decode(w http.ResponseWriter, r *http.Request, value any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message, "status": status})
}
func writeKubeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case apierrors.IsNotFound(err):
		status = http.StatusNotFound
	case apierrors.IsAlreadyExists(err):
		status = http.StatusConflict
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		status = http.StatusBadRequest
	case apierrors.IsForbidden(err):
		status = http.StatusForbidden
	case errors.Is(err, context.Canceled):
		status = 499
	}
	writeError(w, status, fmt.Sprint(err))
}
