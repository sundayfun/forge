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
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const workloadNamespace = "forge-workloads"

// workloadTarget returns the Kubernetes client and namespace where a
// WorkloadCluster's training and inference objects belong. Local simulation
// deliberately uses the underlay; the CAPI backend always uses CCP credentials.
func workloadTarget(ctx context.Context, underlay client.Client, backend string, cluster *forgev1alpha1.WorkloadCluster) (client.Client, string, error) {
	if backend == "local" {
		return underlay, cluster.Namespace, nil
	}
	raw, err := workloadKubeconfig(ctx, underlay, cluster)
	if err != nil {
		return nil, "", err
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		return nil, "", fmt.Errorf("load workload kubeconfig: %w", err)
	}
	config.QPS = 20
	config.Burst = 30
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, "", err
	}
	target, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return nil, "", fmt.Errorf("create workload client: %w", err)
	}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: workloadNamespace, Labels: map[string]string{LabelManagedBy: ManagedByForge}}}
	if err := target.Create(ctx, namespace); err != nil && !apierrors.IsAlreadyExists(err) {
		return nil, "", fmt.Errorf("create workload namespace: %w", err)
	}
	return target, workloadNamespace, nil
}

// Use the original Kamaji/CAPI kubeconfig for in-underlay reconciliation. The
// copied Forge kubeconfig intentionally points at the host relay for users.
func workloadKubeconfig(ctx context.Context, underlay client.Client, cluster *forgev1alpha1.WorkloadCluster) ([]byte, error) {
	sources := []struct {
		name string
		keys []string
	}{
		{name: cluster.Name + "-admin-kubeconfig", keys: []string{"admin.svc"}},
		{name: cluster.Name + "-kubeconfig", keys: []string{"value", "kubeconfig"}},
	}
	for _, source := range sources {
		secret := &corev1.Secret{}
		if err := underlay.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: source.name}, secret); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		for _, key := range source.keys {
			if raw := secret.Data[key]; len(raw) > 0 {
				return raw, nil
			}
		}
	}
	return nil, fmt.Errorf("workload kubeconfig for %s/%s is not ready", cluster.Namespace, cluster.Name)
}
