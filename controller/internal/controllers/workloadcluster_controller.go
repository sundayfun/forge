package controllers

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	workloadClusterFinalizer = "forge.sunday.fun/workload-cluster"
	workstationEndpointHost  = "192.168.104.2"
)

type WorkloadClusterReconciler struct {
	client.Client
	Config Config
}

func (r *WorkloadClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := r.Get(ctx, req.NamespacedName, cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !cluster.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, cluster)
	}
	if controllerutil.AddFinalizer(cluster, workloadClusterFinalizer) {
		if err := r.Update(ctx, cluster); err != nil {
			return ctrl.Result{}, err
		}
	}
	if r.Config.WorkloadClusterBackend == "local" {
		return r.reconcileSimulation(ctx, cluster)
	}
	return r.reconcileCAPI(ctx, cluster)
}

func (r *WorkloadClusterReconciler) reconcileSimulation(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster) (ctrl.Result, error) {
	before := cluster.DeepCopy()
	cluster.Status.Provider = "LocalSimulation"
	cluster.Status.CCPEndpoint = "https://kubernetes.default.svc"
	cluster.Status.CAPIClusterRef = ""
	cluster.Status.KubeconfigSecretRef = ""
	cluster.Status.ReadyNodes = 0
	cluster.Status.Phase = forgev1alpha1.PhaseReady
	cluster.Status.ObservedGeneration = cluster.Generation
	setCondition(&cluster.Status.Conditions, cluster.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "SimulationReady", "local namespace simulation is ready")
	return ctrl.Result{RequeueAfter: 10 * time.Second}, patchStatus(ctx, r.Client, before, cluster)
}

func (r *WorkloadClusterReconciler) reconcileCAPI(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster) (ctrl.Result, error) {
	apiPort, err := r.allocateEndpointPort(ctx, cluster)
	if err != nil {
		return r.fail(ctx, cluster, "EndpointAllocationError", err)
	}
	konnectivityPort := apiPort + 1000
	if err := r.ensureForgeCluster(ctx, cluster, apiPort); err != nil {
		return r.fail(ctx, cluster, "InfrastructureError", err)
	}
	if err := r.ensureKamajiControlPlane(ctx, cluster, apiPort, konnectivityPort); err != nil {
		return r.fail(ctx, cluster, "CCPError", err)
	}
	if err := r.ensureCAPICluster(ctx, cluster, apiPort); err != nil {
		return r.fail(ctx, cluster, "ClusterAPIError", err)
	}
	if err := r.ensureHostEndpoint(ctx, cluster, apiPort, konnectivityPort); err != nil {
		return r.fail(ctx, cluster, "EndpointError", err)
	}

	ready, err := r.endpointReady(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	kubeconfigName, kubeconfigReady, err := r.ensureUserKubeconfig(ctx, cluster, apiPort)
	if err != nil {
		return r.fail(ctx, cluster, "KubeconfigError", err)
	}
	addonsReady := false
	progressReason := "ControlPlaneProgressing"
	progressMessage := "waiting for Kamaji, host relay, admin kubeconfig, and workload add-ons"
	if kubeconfigReady {
		target, _, targetErr := workloadTarget(ctx, r.Client, r.Config.WorkloadClusterBackend, cluster)
		if targetErr != nil {
			progressReason = "WorkloadAPIProgressing"
			progressMessage = fmt.Sprintf("waiting for workload API: %v", targetErr)
		} else if err := ensureWorkloadAddons(ctx, target, cluster); err != nil {
			return r.fail(ctx, cluster, "AddonError", err)
		} else {
			addonsReady = true
		}
	}
	readyNodes, err := r.readyNodes(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	before := cluster.DeepCopy()
	cluster.Status.Provider = "CAPI-Kamaji"
	cluster.Status.CCPEndpoint = fmt.Sprintf("https://%s:%d", workstationEndpointHost, apiPort)
	cluster.Status.CAPIClusterRef = cluster.Name
	cluster.Status.KubeconfigSecretRef = kubeconfigName
	cluster.Status.ReadyNodes = readyNodes
	cluster.Status.ObservedGeneration = cluster.Generation
	if ready && kubeconfigReady && addonsReady {
		cluster.Status.Phase = forgev1alpha1.PhaseReady
		setCondition(&cluster.Status.Conditions, cluster.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "ControlPlaneReady", "CCP, host relay, admin kubeconfig, and workload add-ons are ready")
	} else {
		cluster.Status.Phase = forgev1alpha1.PhaseProgressing
		setCondition(&cluster.Status.Conditions, cluster.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, progressReason, progressMessage)
	}
	if err := patchStatus(ctx, r.Client, before, cluster); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
}

func (r *WorkloadClusterReconciler) ensureForgeCluster(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster, port int32) error {
	obj := object("infrastructure.cluster.x-k8s.io", "v1alpha1", "ForgeCluster", cluster)
	return r.ensureUnstructured(ctx, obj, map[string]any{"controlPlaneEndpoint": map[string]any{"host": workstationEndpointHost, "port": int64(port)}, "externalManagedControlPlane": true})
}

func (r *WorkloadClusterReconciler) ensureKamajiControlPlane(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster, apiPort, konnectivityPort int32) error {
	obj := object("controlplane.cluster.x-k8s.io", "v1alpha2", "KamajiControlPlane", cluster)
	gatewayEndpoint := fmt.Sprintf("host.lima.internal:%d", apiPort)
	spec := map[string]any{"version": version(cluster), "replicas": int64(1), "dataStoreName": "default", "addons": map[string]any{"coreDNS": map[string]any{}, "kubeProxy": map[string]any{}, "konnectivity": map[string]any{"server": map[string]any{"port": int64(konnectivityPort)}}}, "kubelet": map[string]any{"cgroupfs": "systemd", "preferredAddressTypes": []any{"InternalIP", "ExternalIP", "Hostname"}}, "network": map[string]any{"serviceType": "ClusterIP", "advertiseAddress": workstationEndpointHost, "certSANs": []any{workstationEndpointHost, "127.0.0.1", "localhost", cluster.Name + "." + cluster.Namespace + ".svc"}, "gateway": map[string]any{"name": "forge-host-relay", "namespace": "forge-system", "hostname": gatewayEndpoint, "port": int64(apiPort)}}}
	return r.ensureUnstructured(ctx, obj, spec)
}

func (r *WorkloadClusterReconciler) ensureCAPICluster(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster, port int32) error {
	obj := object("cluster.x-k8s.io", "v1beta2", "Cluster", cluster)
	spec := map[string]any{"clusterNetwork": map[string]any{"pods": map[string]any{"cidrBlocks": []any{podCIDR(cluster)}}, "services": map[string]any{"cidrBlocks": []any{serviceCIDR(cluster)}}, "serviceDomain": "cluster.local"}, "controlPlaneEndpoint": map[string]any{"host": workstationEndpointHost, "port": int64(port)}, "controlPlaneRef": capiReference("controlplane.cluster.x-k8s.io", "KamajiControlPlane", cluster.Name), "infrastructureRef": capiReference("infrastructure.cluster.x-k8s.io", "ForgeCluster", cluster.Name)}
	return r.ensureUnstructured(ctx, obj, spec)
}

func capiReference(apiGroup, kind, name string) map[string]any {
	return map[string]any{"apiGroup": apiGroup, "kind": kind, "name": name}
}

func (r *WorkloadClusterReconciler) ensureHostEndpoint(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster, apiPort, konnectivityPort int32) error {
	obj := object("infrastructure.cluster.x-k8s.io", "v1alpha1", "HostEndpoint", cluster)
	spec := map[string]any{"advertiseAddress": workstationEndpointHost, "serviceRef": map[string]any{"name": cluster.Name}, "ports": []any{map[string]any{"name": "kube-apiserver", "listenPort": int64(apiPort), "targetPort": int64(6443)}, map[string]any{"name": "konnectivity", "listenPort": int64(konnectivityPort), "targetPort": int64(konnectivityPort)}}}
	return r.ensureUnstructured(ctx, obj, spec)
}

func (r *WorkloadClusterReconciler) ensureUnstructured(ctx context.Context, desired *unstructured.Unstructured, spec map[string]any) error {
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(desired.GroupVersionKind())
	key := client.ObjectKeyFromObject(desired)
	if err := r.Get(ctx, key, current); apierrors.IsNotFound(err) {
		desired.Object["spec"] = spec
		return r.Create(ctx, desired)
	} else if err != nil {
		return err
	}
	return nil
}

func (r *WorkloadClusterReconciler) endpointReady(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster) (bool, error) {
	obj := object("infrastructure.cluster.x-k8s.io", "v1alpha1", "HostEndpoint", cluster)
	if err := r.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	ready, _, _ := unstructured.NestedBool(obj.Object, "status", "ready")
	return ready, nil
}

func (r *WorkloadClusterReconciler) ensureUserKubeconfig(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster, port int32) (string, bool, error) {
	name := cluster.Name + "-forge-admin-kubeconfig"
	existing := &corev1.Secret{}
	existingFound := false
	if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: name}, existing); err == nil {
		existingFound = true
		if err := validateKubeconfig(existing.Data["value"]); err == nil {
			return name, true, nil
		}
	} else if !apierrors.IsNotFound(err) {
		return name, false, err
	}
	for _, sourceName := range []string{cluster.Name + "-kubeconfig", cluster.Name + "-admin-kubeconfig"} {
		source := &corev1.Secret{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: sourceName}, source); err != nil {
			continue
		}
		raw := source.Data["value"]
		if len(raw) == 0 {
			raw = source.Data["kubeconfig"]
		}
		if len(raw) == 0 {
			continue
		}
		rewritten, err := rewriteKubeconfig(raw, fmt.Sprintf("https://127.0.0.1:%d", port))
		if err != nil {
			return name, false, err
		}
		if existingFound {
			before := existing.DeepCopy()
			existing.Data = map[string][]byte{"value": rewritten}
			existing.Labels = map[string]string{LabelManagedBy: ManagedByForge, LabelWorkloadCluster: cluster.Name}
			existing.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(cluster, forgev1alpha1.GroupVersion.WithKind("WorkloadCluster"))}
			if err := r.Patch(ctx, existing, client.MergeFrom(before)); err != nil {
				return name, false, err
			}
			return name, true, nil
		}
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cluster.Namespace, Labels: map[string]string{LabelManagedBy: ManagedByForge, LabelWorkloadCluster: cluster.Name}, OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cluster, forgev1alpha1.GroupVersion.WithKind("WorkloadCluster"))}}, Data: map[string][]byte{"value": rewritten}}
		if err := r.Create(ctx, secret); err != nil {
			return name, false, err
		}
		return name, true, nil
	}
	return name, false, nil
}

func rewriteKubeconfig(raw []byte, server string) ([]byte, error) {
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		return nil, err
	}
	if len(cfg.Clusters) == 0 {
		return nil, fmt.Errorf("kubeconfig contains no clusters")
	}
	for _, cluster := range cfg.Clusters {
		cluster.Server = server
	}
	return clientcmd.Write(*cfg)
}

func validateKubeconfig(raw []byte) error {
	_, err := rewriteKubeconfig(raw, "https://127.0.0.1")
	return err
}

func (r *WorkloadClusterReconciler) readyNodes(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster) (int32, error) {
	var pools forgev1alpha1.NodePoolList
	if err := r.List(ctx, &pools, client.InNamespace(cluster.Namespace)); err != nil {
		return 0, err
	}
	var total int32
	for i := range pools.Items {
		if pools.Items[i].Spec.ClusterRef == cluster.Name {
			total += pools.Items[i].Status.ReadyReplicas
		}
	}
	return total, nil
}

func (r *WorkloadClusterReconciler) fail(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster, reason string, err error) (ctrl.Result, error) {
	before := cluster.DeepCopy()
	cluster.Status.Phase = forgev1alpha1.PhaseFailed
	setCondition(&cluster.Status.Conditions, cluster.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, reason, err.Error())
	_ = patchStatus(ctx, r.Client, before, cluster)
	return ctrl.Result{}, err
}

func (r *WorkloadClusterReconciler) reconcileDelete(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster) (ctrl.Result, error) {
	cluster.Status.Phase = forgev1alpha1.PhaseDeleting
	if r.Config.WorkloadClusterBackend == "local" {
		if controllerutil.RemoveFinalizer(cluster, workloadClusterFinalizer) {
			return ctrl.Result{}, r.Update(ctx, cluster)
		}
		return ctrl.Result{}, nil
	}
	for _, gvk := range []schema.GroupVersionKind{{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Cluster"}, {Group: "controlplane.cluster.x-k8s.io", Version: "v1alpha2", Kind: "KamajiControlPlane"}, {Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha1", Kind: "HostEndpoint"}, {Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha1", Kind: "ForgeCluster"}} {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		obj.SetName(cluster.Name)
		obj.SetNamespace(cluster.Namespace)
		if err := r.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	}
	if controllerutil.RemoveFinalizer(cluster, workloadClusterFinalizer) {
		return ctrl.Result{}, r.Update(ctx, cluster)
	}
	return ctrl.Result{}, nil
}

func object(group, version, kind string, cluster *forgev1alpha1.WorkloadCluster) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: group, Version: version, Kind: kind})
	obj.SetName(cluster.Name)
	obj.SetNamespace(cluster.Namespace)
	obj.SetLabels(map[string]string{LabelManagedBy: ManagedByForge, LabelTenant: cluster.Spec.TenantRef, LabelWorkloadCluster: cluster.Name, "cluster.x-k8s.io/cluster-name": cluster.Name})
	return obj
}
func endpointPort(cluster *forgev1alpha1.WorkloadCluster) int32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(cluster.Namespace + "/" + cluster.Name))
	return 16443 + int32(h.Sum32()%500)
}

func (r *WorkloadClusterReconciler) allocateEndpointPort(ctx context.Context, cluster *forgev1alpha1.WorkloadCluster) (int32, error) {
	existing := object("infrastructure.cluster.x-k8s.io", "v1alpha1", "HostEndpoint", cluster)
	if err := r.Get(ctx, client.ObjectKeyFromObject(existing), existing); err == nil {
		ports, _, _ := unstructured.NestedSlice(existing.Object, "spec", "ports")
		for _, raw := range ports {
			port, ok := raw.(map[string]any)
			if ok && port["name"] == "kube-apiserver" {
				if value, ok := port["listenPort"].(int64); ok {
					return int32(value), nil
				}
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return 0, err
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha1", Kind: "HostEndpointList"})
	if err := r.List(ctx, list); err != nil {
		return 0, err
	}
	used := map[int32]bool{}
	for i := range list.Items {
		ports, _, _ := unstructured.NestedSlice(list.Items[i].Object, "spec", "ports")
		for _, raw := range ports {
			if port, ok := raw.(map[string]any); ok && port["name"] == "kube-apiserver" {
				if value, ok := port["listenPort"].(int64); ok {
					used[int32(value)] = true
				}
			}
		}
	}
	start := endpointPort(cluster)
	for offset := int32(0); offset < 500; offset++ {
		candidate := int32(16443) + (start-16443+offset)%500
		if !used[candidate] {
			return candidate, nil
		}
	}
	return 0, fmt.Errorf("no free host relay ports in 16443-16942")
}
func version(cluster *forgev1alpha1.WorkloadCluster) string {
	if cluster.Spec.KubernetesVersion != "" {
		return strings.TrimPrefix(cluster.Spec.KubernetesVersion, "v")
	}
	return "1.36.2"
}
func podCIDR(cluster *forgev1alpha1.WorkloadCluster) string {
	if cluster.Spec.Network.PodCIDR != "" {
		return cluster.Spec.Network.PodCIDR
	}
	return "10.244.0.0/16"
}
func serviceCIDR(cluster *forgev1alpha1.WorkloadCluster) string {
	if cluster.Spec.Network.ServiceCIDR != "" {
		return cluster.Spec.Network.ServiceCIDR
	}
	return "10.96.0.0/12"
}

func (r *WorkloadClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&forgev1alpha1.WorkloadCluster{}).Owns(&forgev1alpha1.NodePool{}).Complete(r)
}
