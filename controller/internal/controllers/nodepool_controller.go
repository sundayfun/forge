package controllers

import (
	"context"
	"fmt"
	"strings"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const nodePoolFinalizer = "forge.sunday.fun/node-pool"

type NodePoolReconciler struct {
	client.Client
	Config Config
}

func (r *NodePoolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	pool := &forgev1alpha1.NodePool{}
	if err := r.Get(ctx, req.NamespacedName, pool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !pool.DeletionTimestamp.IsZero() {
		return r.delete(ctx, pool)
	}
	if controllerutil.AddFinalizer(pool, nodePoolFinalizer) {
		if err := r.Update(ctx, pool); err != nil {
			return ctrl.Result{}, err
		}
	}
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: pool.Namespace, Name: pool.Spec.ClusterRef}, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if message, err := r.quotaViolation(ctx, pool, cluster); err != nil {
		return ctrl.Result{}, err
	} else if message != "" {
		before := pool.DeepCopy()
		pool.Status.Phase = forgev1alpha1.PhasePending
		pool.Status.ObservedGeneration = pool.Generation
		setCondition(&pool.Status.Conditions, pool.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "GPUQuotaExceeded", message)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, patchStatus(ctx, r.Client, before, pool)
	}
	if r.Config.WorkloadClusterBackend == "local" {
		before := pool.DeepCopy()
		pool.Status.Phase = forgev1alpha1.PhaseReady
		pool.Status.Replicas = pool.Spec.Replicas
		pool.Status.ReadyReplicas = pool.Spec.Replicas
		pool.Status.ObservedGeneration = pool.Generation
		setCondition(&pool.Status.Conditions, pool.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "SimulationReady", "simulated node pool is ready")
		return ctrl.Result{RequeueAfter: 10 * time.Second}, patchStatus(ctx, r.Client, before, pool)
	}
	if cluster.Status.Phase != forgev1alpha1.PhaseReady {
		before := pool.DeepCopy()
		pool.Status.Phase = forgev1alpha1.PhasePending
		setCondition(&pool.Status.Conditions, pool.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "ClusterNotReady", "waiting for workload cluster control plane")
		return ctrl.Result{RequeueAfter: 3 * time.Second}, patchStatus(ctx, r.Client, before, pool)
	}
	if err := r.ensureMachineTemplate(ctx, pool, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureBootstrapTemplate(ctx, pool, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.ensureMachineDeployment(ctx, pool, cluster); err != nil {
		return ctrl.Result{}, err
	}
	return r.refreshStatus(ctx, pool)
}

func (r *NodePoolReconciler) ensureMachineTemplate(ctx context.Context, pool *forgev1alpha1.NodePool, cluster *forgev1alpha1.WorkloadCluster) error {
	obj := poolObject("infrastructure.cluster.x-k8s.io", "v1alpha1", "ForgeMachineTemplate", pool, cluster)
	spec, err := forgeMachineTemplateSpec(pool, cluster)
	if err != nil {
		return err
	}
	obj.Object["spec"] = spec
	return r.createOnly(ctx, obj)
}

func forgeMachineTemplateSpec(pool *forgev1alpha1.NodePool, cluster *forgev1alpha1.WorkloadCluster) (map[string]any, error) {
	selector, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&pool.Spec.Selector)
	if err != nil {
		return nil, fmt.Errorf("convert node pool selector: %w", err)
	}
	return map[string]any{"template": map[string]any{
		"metadata": map[string]any{"labels": map[string]any{
			LabelWorkloadCluster:         pool.Spec.ClusterRef,
			"forge.sunday.fun/node-pool": pool.Name,
			"forge.sunday.fun/purpose":   string(cluster.Spec.Purpose),
		}},
		"spec": map[string]any{
			"hostClassRef": pool.Spec.HostClassRef,
			"selector":     selector,
			"resources": map[string]any{
				"cpus":         int64(cpu(pool)),
				"memory":       memory(pool),
				"disk":         disk(pool),
				"architecture": architecture(pool),
				"gpuModel":     pool.Spec.GPU.Model,
				"gpuCount":     int64(pool.Spec.GPU.Count),
				"simulatedGPU": pool.Spec.GPU.Simulated,
			},
		}}}, nil
}

func (r *NodePoolReconciler) ensureBootstrapTemplate(ctx context.Context, pool *forgev1alpha1.NodePool, cluster *forgev1alpha1.WorkloadCluster) error {
	obj := poolObject("bootstrap.cluster.x-k8s.io", "v1beta2", "KubeadmConfigTemplate", pool, cluster)
	k8sVersion := strings.TrimPrefix(cluster.Spec.KubernetesVersion, "v")
	if k8sVersion == "" {
		k8sVersion = "1.36.2"
	}
	minor := strings.Join(strings.Split(k8sVersion, ".")[:2], ".")
	commands := []any{"swapoff -a", kubernetesInstallCommand(minor), "systemctl enable kubelet"}
	obj.Object["spec"] = map[string]any{"template": map[string]any{"spec": map[string]any{"preKubeadmCommands": commands, "joinConfiguration": map[string]any{"nodeRegistration": map[string]any{"criSocket": "unix:///run/containerd/containerd.sock", "kubeletExtraArgs": kubeletExtraArgs()}}}}}
	return r.createOnly(ctx, obj)
}

func kubeletExtraArgs() []any {
	return []any{
		map[string]any{"name": "provider-id", "value": "{{ forge_provider_id }}"},
		map[string]any{"name": "fail-cgroupv1", "value": "false"},
	}
}

func kubernetesInstallCommand(minor string) string {
	return fmt.Sprintf(`set -eu
if command -v apt-get >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  apt-get update
  apt-get install -y curl gpg
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://pkgs.k8s.io/core:/stable:/v%[1]s/deb/Release.key | gpg --dearmor --yes -o /etc/apt/keyrings/kubernetes-apt-keyring.gpg
  echo 'deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.gpg] https://pkgs.k8s.io/core:/stable:/v%[1]s/deb/ /' > /etc/apt/sources.list.d/kubernetes.list
  apt-get update
  apt-get install -y kubelet kubeadm
  apt-mark hold kubelet kubeadm
elif command -v dnf >/dev/null 2>&1 || command -v yum >/dev/null 2>&1; then
  manager=dnf
  command -v dnf >/dev/null 2>&1 || manager=yum
  cat > /etc/yum.repos.d/kubernetes.repo <<'EOF'
[kubernetes]
name=Kubernetes
baseurl=https://pkgs.k8s.io/core:/stable:/v%[1]s/rpm/
enabled=1
gpgcheck=1
gpgkey=https://pkgs.k8s.io/core:/stable:/v%[1]s/rpm/repodata/repomd.xml.key
EOF
  "$manager" install -y kubelet kubeadm
elif command -v zypper >/dev/null 2>&1; then
  rpm --import https://pkgs.k8s.io/core:/stable:/v%[1]s/rpm/repodata/repomd.xml.key
  zypper --non-interactive addrepo --refresh https://pkgs.k8s.io/core:/stable:/v%[1]s/rpm/ kubernetes || true
  zypper --non-interactive --gpg-auto-import-keys refresh
  zypper --non-interactive install kubelet kubeadm
elif command -v pacman >/dev/null 2>&1; then
  pacman -Sy --noconfirm kubelet kubeadm
elif command -v apk >/dev/null 2>&1; then
  apk add kubelet kubeadm
else
  echo 'no supported package manager found for kubelet and kubeadm' >&2
  exit 1
fi`, minor)
}

func (r *NodePoolReconciler) ensureMachineDeployment(ctx context.Context, pool *forgev1alpha1.NodePool, cluster *forgev1alpha1.WorkloadCluster) error {
	obj := poolObject("cluster.x-k8s.io", "v1beta2", "MachineDeployment", pool, cluster)
	labels := map[string]any{"cluster.x-k8s.io/cluster-name": cluster.Name, LabelWorkloadCluster: cluster.Name, "forge.sunday.fun/node-pool": pool.Name, "forge.sunday.fun/purpose": string(cluster.Spec.Purpose)}
	obj.Object["spec"] = map[string]any{"clusterName": cluster.Name, "replicas": int64(pool.Spec.Replicas), "selector": map[string]any{"matchLabels": labels}, "template": map[string]any{"metadata": map[string]any{"labels": labels}, "spec": map[string]any{"clusterName": cluster.Name, "version": versionWithV(cluster), "bootstrap": map[string]any{"configRef": capiReference("bootstrap.cluster.x-k8s.io", "KubeadmConfigTemplate", pool.Name)}, "infrastructureRef": capiReference("infrastructure.cluster.x-k8s.io", "ForgeMachineTemplate", pool.Name)}}}
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(obj.GroupVersionKind())
	key := client.ObjectKeyFromObject(obj)
	if err := r.Get(ctx, key, current); apierrors.IsNotFound(err) {
		return r.Create(ctx, obj)
	} else if err != nil {
		return err
	}
	replicas, _, _ := unstructured.NestedInt64(current.Object, "spec", "replicas")
	if replicas != int64(pool.Spec.Replicas) {
		before := current.DeepCopy()
		_ = unstructured.SetNestedField(current.Object, int64(pool.Spec.Replicas), "spec", "replicas")
		return r.Patch(ctx, current, client.MergeFrom(before))
	}
	return nil
}

func (r *NodePoolReconciler) refreshStatus(ctx context.Context, pool *forgev1alpha1.NodePool) (ctrl.Result, error) {
	md := &unstructured.Unstructured{}
	md.SetGroupVersionKind(schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineDeployment"})
	if err := r.Get(ctx, client.ObjectKey{Namespace: pool.Namespace, Name: pool.Name}, md); err != nil {
		return ctrl.Result{}, err
	}
	replicas, _, _ := unstructured.NestedInt64(md.Object, "status", "replicas")
	ready, _, _ := unstructured.NestedInt64(md.Object, "status", "readyReplicas")
	nodes, err := r.machineStatuses(ctx, pool)
	if err != nil {
		return ctrl.Result{}, err
	}
	before := pool.DeepCopy()
	pool.Status.Replicas = int32(replicas)
	pool.Status.ReadyReplicas = int32(ready)
	pool.Status.MachineDeploymentRef = pool.Name
	pool.Status.Nodes = nodes
	pool.Status.ObservedGeneration = pool.Generation
	if ready >= int64(pool.Spec.Replicas) {
		pool.Status.Phase = forgev1alpha1.PhaseReady
		setCondition(&pool.Status.Conditions, pool.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "MachinesReady", "all machines are ready")
	} else {
		pool.Status.Phase = forgev1alpha1.PhaseProgressing
		setCondition(&pool.Status.Conditions, pool.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "MachinesProgressing", fmt.Sprintf("%d of %d machines are ready", ready, pool.Spec.Replicas))
	}
	if err := patchStatus(ctx, r.Client, before, pool); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
}

func (r *NodePoolReconciler) machineStatuses(ctx context.Context, pool *forgev1alpha1.NodePool) ([]forgev1alpha1.NodePoolNodeStatus, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineList"})
	if err := r.List(ctx, list, client.InNamespace(pool.Namespace), client.MatchingLabels{"forge.sunday.fun/node-pool": pool.Name}); err != nil {
		return nil, err
	}
	out := make([]forgev1alpha1.NodePoolNodeStatus, 0, len(list.Items))
	for i := range list.Items {
		item := &list.Items[i]
		providerID, _, _ := unstructured.NestedString(item.Object, "spec", "providerID")
		nodeName, _, _ := unstructured.NestedString(item.Object, "status", "nodeRef", "name")
		infraName, _, _ := unstructured.NestedString(item.Object, "spec", "infrastructureRef", "name")
		out = append(out, forgev1alpha1.NodePoolNodeStatus{Name: nodeName, ProviderID: providerID, HostProvisionRef: infraName})
	}
	return out, nil
}

func (r *NodePoolReconciler) createOnly(ctx context.Context, obj *unstructured.Unstructured) error {
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(obj.GroupVersionKind())
	if err := r.Get(ctx, client.ObjectKeyFromObject(obj), current); apierrors.IsNotFound(err) {
		return r.Create(ctx, obj)
	} else {
		return err
	}
}

func (r *NodePoolReconciler) quotaViolation(ctx context.Context, pool *forgev1alpha1.NodePool, cluster *forgev1alpha1.WorkloadCluster) (string, error) {
	tenant := &forgev1alpha1.Tenant{}
	if err := r.Get(ctx, client.ObjectKey{Name: cluster.Spec.TenantRef}, tenant); err != nil {
		return "", err
	}
	var pools forgev1alpha1.NodePoolList
	if err := r.List(ctx, &pools, client.InNamespace(pool.Namespace)); err != nil {
		return "", err
	}
	var requested int32
	for i := range pools.Items {
		candidate := &pools.Items[i]
		candidateCluster := &forgev1alpha1.WorkloadCluster{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: pool.Namespace, Name: candidate.Spec.ClusterRef}, candidateCluster); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return "", err
		}
		if candidateCluster.Spec.TenantRef == tenant.Name && candidateCluster.Spec.Purpose == cluster.Spec.Purpose {
			requested += candidate.Spec.Replicas * candidate.Spec.GPU.Count
		}
	}
	quota := tenant.Spec.TrainingGPUQuota
	if cluster.Spec.Purpose == forgev1alpha1.PurposeInference {
		quota = tenant.Spec.InferenceGPUQuota
	}
	if requested > quota {
		return fmt.Sprintf("%s NodePools request %d GPUs but tenant %s quota is %d", cluster.Spec.Purpose, requested, tenant.Name, quota), nil
	}
	return "", nil
}
func (r *NodePoolReconciler) delete(ctx context.Context, pool *forgev1alpha1.NodePool) (ctrl.Result, error) {
	if r.Config.WorkloadClusterBackend == "local" {
		if controllerutil.RemoveFinalizer(pool, nodePoolFinalizer) {
			return ctrl.Result{}, r.Update(ctx, pool)
		}
		return ctrl.Result{}, nil
	}
	for _, gvk := range []schema.GroupVersionKind{{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineDeployment"}, {Group: "bootstrap.cluster.x-k8s.io", Version: "v1beta2", Kind: "KubeadmConfigTemplate"}, {Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha1", Kind: "ForgeMachineTemplate"}} {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(gvk)
		obj.SetNamespace(pool.Namespace)
		obj.SetName(pool.Name)
		if err := r.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	}
	if controllerutil.RemoveFinalizer(pool, nodePoolFinalizer) {
		return ctrl.Result{}, r.Update(ctx, pool)
	}
	return ctrl.Result{}, nil
}
func poolObject(group, version, kind string, pool *forgev1alpha1.NodePool, cluster *forgev1alpha1.WorkloadCluster) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: group, Version: version, Kind: kind})
	obj.SetNamespace(pool.Namespace)
	obj.SetName(pool.Name)
	obj.SetLabels(map[string]string{LabelManagedBy: ManagedByForge, LabelWorkloadCluster: cluster.Name, "cluster.x-k8s.io/cluster-name": cluster.Name, "forge.sunday.fun/node-pool": pool.Name})
	return obj
}
func cpu(pool *forgev1alpha1.NodePool) int32 {
	if pool.Spec.Resources.CPUs > 0 {
		return pool.Spec.Resources.CPUs
	}
	return 2
}
func memory(pool *forgev1alpha1.NodePool) string {
	if pool.Spec.Resources.Memory != "" {
		return pool.Spec.Resources.Memory
	}
	return "4Gi"
}
func disk(pool *forgev1alpha1.NodePool) string {
	if pool.Spec.Resources.Disk != "" {
		return pool.Spec.Resources.Disk
	}
	return "20Gi"
}
func architecture(pool *forgev1alpha1.NodePool) string {
	if pool.Spec.Resources.Architecture != "" {
		return pool.Spec.Resources.Architecture
	}
	return "native"
}
func versionWithV(cluster *forgev1alpha1.WorkloadCluster) string {
	if cluster.Spec.KubernetesVersion != "" {
		return cluster.Spec.KubernetesVersion
	}
	return "v1.36.2"
}
func (r *NodePoolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&forgev1alpha1.NodePool{}).Complete(r)
}
