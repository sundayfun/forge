package controllers

import (
	"context"
	"fmt"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type InferenceProfileReconciler struct{ client.Client }

func (r *InferenceProfileReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	profile := &forgev1alpha1.InferenceProfile{}
	if err := r.Get(ctx, req.NamespacedName, profile); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := profile.DeepCopy()
	profile.Status.ObservedGeneration = profile.Generation
	switch {
	case profile.Spec.Engine != forgev1alpha1.EngineKServe && profile.Spec.Engine != forgev1alpha1.EngineLLMD:
		profile.Status.Phase = forgev1alpha1.PhaseFailed
		setCondition(&profile.Status.Conditions, profile.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "UnsupportedEngine", fmt.Sprintf("unsupported engine %q", profile.Spec.Engine))
	case profile.Spec.Image == "":
		profile.Status.Phase = forgev1alpha1.PhaseFailed
		setCondition(&profile.Status.Conditions, profile.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "ImageRequired", "profile image must be set")
	default:
		profile.Status.Phase = forgev1alpha1.PhaseReady
		setCondition(&profile.Status.Conditions, profile.Generation, forgev1alpha1.ConditionAccepted, metav1.ConditionTrue, "Valid", "inference profile accepted")
		setCondition(&profile.Status.Conditions, profile.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "Available", "inference profile is available")
	}
	return ctrl.Result{}, patchStatus(ctx, r.Client, before, profile)
}

func (r *InferenceProfileReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&forgev1alpha1.InferenceProfile{}).Complete(r)
}
