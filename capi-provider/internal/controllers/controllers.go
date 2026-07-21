package controllers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const machineFinalizer = "infrastructure.cluster.x-k8s.io/host-provision"

type ForgeClusterReconciler struct{ client.Client }

func (r *ForgeClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &infrav1.ForgeCluster{}
	if err := r.Get(ctx, req.NamespacedName, cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := cluster.DeepCopy()
	endpoint := &infrav1.HostEndpoint{}
	err := r.Get(ctx, req.NamespacedName, endpoint)
	ready := err == nil && endpoint.Status.Ready
	cluster.Status.Ready = ready
	cluster.Status.Initialization.Provisioned = ptr(ready)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if err := r.Status().Patch(ctx, cluster, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
}

func (r *ForgeClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&infrav1.ForgeCluster{}).Complete(r)
}

type ForgeMachineReconciler struct{ client.Client }

func (r *ForgeMachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	machine := &infrav1.ForgeMachine{}
	if err := r.Get(ctx, req.NamespacedName, machine); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !machine.DeletionTimestamp.IsZero() {
		provision := &infrav1.HostProvision{ObjectMeta: metav1.ObjectMeta{Name: machine.Name, Namespace: machine.Namespace}}
		if err := r.Delete(ctx, provision); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		if err := r.Get(ctx, req.NamespacedName, provision); err == nil {
			return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
		}
		if controllerutil.RemoveFinalizer(machine, machineFinalizer) {
			return ctrl.Result{}, r.Update(ctx, machine)
		}
		return ctrl.Result{}, nil
	}
	if controllerutil.AddFinalizer(machine, machineFinalizer) {
		if err := r.Update(ctx, machine); err != nil {
			return ctrl.Result{}, err
		}
	}

	owner, bootstrap, clusterName, err := r.machineBootstrap(ctx, machine)
	if err != nil {
		return ctrl.Result{}, err
	}
	if bootstrap == "" {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	tokenName := machine.Name + "-agent-token"
	if err := r.ensureToken(ctx, machine, tokenName); err != nil {
		return ctrl.Result{}, err
	}
	provision := &infrav1.HostProvision{}
	key := types.NamespacedName{Namespace: machine.Namespace, Name: machine.Name}
	if err := r.Get(ctx, key, provision); apierrors.IsNotFound(err) {
		provision = newHostProvision(machine, owner, bootstrap, clusterName, tokenName)
		if err := controllerutil.SetControllerReference(machine, provision, r.Scheme()); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, provision); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}

	if provision.Status.ProviderID != "" && (machine.Spec.ProviderID == nil || *machine.Spec.ProviderID != provision.Status.ProviderID) {
		beforeSpec := machine.DeepCopy()
		machine.Spec.ProviderID = &provision.Status.ProviderID
		if err := r.Patch(ctx, machine, client.MergeFrom(beforeSpec)); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := machine.DeepCopy()
	machine.Status.ProviderID = provision.Status.ProviderID
	machine.Status.Addresses = append([]infrav1.MachineAddress(nil), provision.Status.Addresses...)
	ready := provision.Status.Phase == infrav1.HostProvisionRunning
	machine.Status.Ready = ready
	machine.Status.Initialization.Provisioned = ptr(ready)
	if err := r.Status().Patch(ctx, machine, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
}

func newHostProvision(machine *infrav1.ForgeMachine, owner, bootstrap, clusterName, tokenName string) *infrav1.HostProvision {
	labels := make(map[string]string, len(machine.Labels)+1)
	for key, value := range machine.Labels {
		labels[key] = value
	}
	labels["cluster.x-k8s.io/cluster-name"] = clusterName
	return &infrav1.HostProvision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      machine.Name,
			Namespace: machine.Namespace,
			Labels:    labels,
		},
		Spec: infrav1.HostProvisionSpec{
			ClusterName:         clusterName,
			MachineName:         owner,
			HostClassRef:        machine.Spec.HostClassRef,
			Selector:            *machine.Spec.Selector.DeepCopy(),
			Resources:           machine.Spec.Resources,
			BootstrapSecretRef:  corev1.LocalObjectReference{Name: bootstrap},
			AgentTokenSecretRef: corev1.LocalObjectReference{Name: tokenName},
		},
	}
}

func (r *ForgeMachineReconciler) machineBootstrap(ctx context.Context, infra *infrav1.ForgeMachine) (string, string, string, error) {
	for _, ref := range infra.OwnerReferences {
		if ref.Kind != "Machine" {
			continue
		}
		machine := &unstructured.Unstructured{}
		machine.SetGroupVersionKind(schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "Machine"})
		if err := r.Get(ctx, types.NamespacedName{Namespace: infra.Namespace, Name: ref.Name}, machine); err != nil {
			return "", "", "", err
		}
		bootstrap, _, _ := unstructured.NestedString(machine.Object, "spec", "bootstrap", "dataSecretName")
		clusterName, _, _ := unstructured.NestedString(machine.Object, "spec", "clusterName")
		return ref.Name, bootstrap, clusterName, nil
	}
	return "", "", "", nil
}

func (r *ForgeMachineReconciler) ensureToken(ctx context.Context, owner *infrav1.ForgeMachine, name string) error {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: owner.Namespace, Name: name}
	if err := r.Get(ctx, key, secret); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: owner.Namespace}, StringData: map[string]string{"token": hex.EncodeToString(raw)}}
	if err := controllerutil.SetControllerReference(owner, secret, r.Scheme()); err != nil {
		return err
	}
	return r.Create(ctx, secret)
}

func (r *ForgeMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&infrav1.ForgeMachine{}).Owns(&infrav1.HostProvision{}).Complete(r)
}

func ptr(v bool) *bool { return &v }
