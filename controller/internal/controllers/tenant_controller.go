package controllers

import (
	"context"
	"fmt"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type TenantReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

func (r *TenantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	tenant := &forgev1alpha1.Tenant{}
	if err := r.Get(ctx, req.NamespacedName, tenant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	namespace := tenantNamespace(tenant)
	ns := &corev1.Namespace{}
	err := r.Get(ctx, types.NamespacedName{Name: namespace}, ns)
	if apierrors.IsNotFound(err) {
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   namespace,
			Labels: map[string]string{LabelTenant: tenant.Name, LabelManagedBy: ManagedByForge},
		}}
		if err := r.Create(ctx, ns); err != nil {
			return ctrl.Result{}, fmt.Errorf("create tenant namespace: %w", err)
		}
	} else if err != nil {
		return ctrl.Result{}, err
	}

	before := tenant.DeepCopy()
	tenant.Status.Namespace = namespace
	tenant.Status.ObservedGeneration = tenant.Generation
	setCondition(&tenant.Status.Conditions, tenant.Generation, forgev1alpha1.ConditionAccepted, metav1.ConditionTrue, "Valid", "tenant configuration accepted")
	setCondition(&tenant.Status.Conditions, tenant.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "NamespaceReady", "tenant namespace is present; workload clusters are created explicitly")
	if err := patchStatus(ctx, r.Client, before, tenant); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *TenantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&forgev1alpha1.Tenant{}).
		Complete(r)
}
