package controllers

import (
	"context"
	"errors"
	"testing"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	"github.com/sundayfun/forge/host-provider/internal/driver"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type unexpectedDriver struct{}

func (unexpectedDriver) Ensure(context.Context, driver.Request) (driver.Host, error) {
	panic("driver must not be called for a different HostClass")
}

func (unexpectedDriver) Delete(context.Context, string) error {
	panic("driver must not be called for a different HostClass")
}

type failingDriver struct{}

func (failingDriver) Ensure(context.Context, driver.Request) (driver.Host, error) {
	return driver.Host{}, errors.New("temporary host failure")
}

func (failingDriver) Delete(context.Context, string) error { return nil }

func TestLimaReconcilerIgnoresOtherHostClasses(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	provision := &infrav1.HostProvision{
		ObjectMeta: metav1.ObjectMeta{Name: "machine-1", Namespace: "forge-acme"},
		Spec:       infrav1.HostProvisionSpec{HostClassRef: "baremetal-nvidia"},
	}
	reconciler := &HostProvisionReconciler{
		Client:       fake.NewClientBuilder().WithScheme(scheme).WithObjects(provision).Build(),
		Driver:       unexpectedDriver{},
		HostClassRef: "lima",
	}

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: provision.Namespace, Name: provision.Name}}); err != nil {
		t.Fatal(err)
	}
}

func TestHostFailureUsesBoundedRequeueAndStableFailedStatus(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := infrav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	provision := &infrav1.HostProvision{
		ObjectMeta: metav1.ObjectMeta{Name: "machine-1", Namespace: "forge-acme"},
		Spec: infrav1.HostProvisionSpec{
			HostClassRef:        "lima",
			BootstrapSecretRef:  corev1.LocalObjectReference{Name: "bootstrap"},
			AgentTokenSecretRef: corev1.LocalObjectReference{Name: "agent-token"},
		},
	}
	bootstrap := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "bootstrap", Namespace: provision.Namespace}, Data: map[string][]byte{"value": []byte("#cloud-config")}}
	token := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "agent-token", Namespace: provision.Namespace}, Data: map[string][]byte{"token": []byte("token")}}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provision, bootstrap, token).WithStatusSubresource(provision).Build()
	reconciler := &HostProvisionReconciler{Client: kubeClient, Driver: failingDriver{}, HostClassRef: "lima"}
	request := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: provision.Namespace, Name: provision.Name}}

	for i := 0; i < 2; i++ {
		result, err := reconciler.Reconcile(context.Background(), request)
		if err != nil {
			t.Fatalf("reconcile %d returned an error: %v", i+1, err)
		}
		if result.RequeueAfter == 0 {
			t.Fatalf("reconcile %d did not schedule a bounded retry", i+1)
		}
		updated := &infrav1.HostProvision{}
		if err := kubeClient.Get(context.Background(), request.NamespacedName, updated); err != nil {
			t.Fatal(err)
		}
		if updated.Status.Phase != infrav1.HostProvisionFailed {
			t.Fatalf("reconcile %d phase = %q, want %q", i+1, updated.Status.Phase, infrav1.HostProvisionFailed)
		}
	}
}
