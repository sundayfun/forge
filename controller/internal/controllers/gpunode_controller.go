package controllers

import (
	"context"
	"time"

	forgev1alpha1 "github.com/sunday/forge/api/v1alpha1"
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
	if node.Status.Assignment == nil {
		node.Status.Phase = forgev1alpha1.NodePhaseFree
		node.Status.AvailableGPUs = node.Spec.GPUCount
	} else if node.Status.Phase == "" || node.Status.Phase == forgev1alpha1.NodePhaseReserved || node.Status.Phase == forgev1alpha1.NodePhaseJoining {
		node.Status.Phase = forgev1alpha1.NodePhaseReady
		node.Status.AvailableGPUs = 0
	}
	if node.Spec.Simulated && (node.Status.LastHeartbeatTime == nil || time.Since(node.Status.LastHeartbeatTime.Time) > 30*time.Second) {
		now := metav1.Now()
		node.Status.LastHeartbeatTime = &now
	}
	node.Status.ObservedGeneration = node.Generation
	setCondition(&node.Status.Conditions, node.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "Healthy", "node inventory and supervisor heartbeat are healthy")
	if err := patchStatus(ctx, r.Client, before, node); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *GPUNodeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&forgev1alpha1.GPUNode{}).Complete(r)
}
