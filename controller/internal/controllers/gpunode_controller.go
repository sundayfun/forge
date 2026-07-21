package controllers

import (
	"context"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type GPUNodeReconciler struct{ client.Client }

func (r *GPUNodeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	node := &forgev1alpha1.GPUNode{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := node.DeepCopy()
	if node.Status.Phase == "" {
		node.Status.Phase = forgev1alpha1.NodePhasePending
	}
	node.Status.ObservedGeneration = node.Generation
	switch {
	case !nodeEnabled(node):
		setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "Disabled", "node is disabled for new assignments")
	case node.Status.LastHeartbeatTime == nil:
		setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "AwaitingHeartbeat", "waiting for the enrolled host agent to report inventory")
	case time.Since(node.Status.LastHeartbeatTime.Time) > time.Minute:
		setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "AgentOffline", "host agent heartbeat is stale")
	case node.Status.Phase == forgev1alpha1.NodePhaseQuarantined:
		setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "Quarantined", "node requires operator repair before reuse")
	case !validGPUNodeInventory(node):
		if node.Status.Assignment == nil {
			node.Status.Phase = forgev1alpha1.NodePhasePending
		}
		setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "InvalidInventory", "Linux CPU, memory, disk, and NVIDIA GPU inventory is required")
	default:
		if node.Status.Phase == forgev1alpha1.NodePhasePending && node.Status.Assignment == nil {
			node.Status.Phase = forgev1alpha1.NodePhaseFree
		}
		setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "Healthy", "node inventory and host agent heartbeat are healthy")
	}
	if err := patchStatus(ctx, r.Client, before, node); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func validGPUNodeInventory(node *forgev1alpha1.GPUNode) bool {
	return node.Status.CPU.Cores > 0 && node.Status.Memory != "" && len(node.Status.Disks) > 0 && node.Status.OS.Name != "" && node.Status.NVIDIAGPU.Count > 0 && node.Status.NVIDIAGPU.Model != "" && int(node.Status.NVIDIAGPU.Count) <= len(node.Status.NVIDIAGPU.UUIDs)
}

func nodeEnabled(node *forgev1alpha1.GPUNode) bool {
	return node.Spec.Enabled == nil || *node.Spec.Enabled
}

func (r *GPUNodeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&forgev1alpha1.GPUNode{}).Complete(r)
}
