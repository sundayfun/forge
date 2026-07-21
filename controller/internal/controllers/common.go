package controllers

import (
	"context"
	"fmt"
	"os"
	"strings"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	LabelTenant          = "forge.sunday.fun/tenant"
	LabelWorkloadCluster = "forge.sunday.fun/workload-cluster"
	LabelManagedBy       = "app.kubernetes.io/managed-by"
	ManagedByForge       = "forge"
	DefaultRuntimeImage  = "forge-runtime-sim:dev"
)

type Config struct {
	WorkloadClusterBackend string
	RuntimeImage           string
	ArtifactBaseURL        string
}

func ConfigFromEnv() Config {
	cfg := Config{
		WorkloadClusterBackend: strings.ToLower(os.Getenv("FORGE_WORKLOAD_CLUSTER_BACKEND")),
		RuntimeImage:           os.Getenv("FORGE_RUNTIME_IMAGE"),
		ArtifactBaseURL:        os.Getenv("FORGE_ARTIFACT_BASE_URL"),
	}
	if cfg.WorkloadClusterBackend == "" {
		cfg.WorkloadClusterBackend = "local"
	}
	if cfg.RuntimeImage == "" {
		cfg.RuntimeImage = DefaultRuntimeImage
	}
	if cfg.ArtifactBaseURL == "" {
		cfg.ArtifactBaseURL = "http://forge-artifacts.forge-system.svc:8080/artifacts"
	}
	return cfg
}

func setCondition(conditions *[]metav1.Condition, generation int64, conditionType string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(conditions, metav1.Condition{
		Type:               conditionType,
		Status:             status,
		ObservedGeneration: generation,
		Reason:             reason,
		Message:            message,
	})
}

func clusterKey(namespace, name string) string {
	return namespace + "/" + name
}

func tenantNamespace(tenant *forgev1alpha1.Tenant) string {
	if tenant.Spec.Namespace != "" {
		return tenant.Spec.Namespace
	}
	return "forge-" + tenant.Name
}

func patchStatus(ctx context.Context, c client.Client, before client.Object, after client.Object) error {
	if err := c.Status().Patch(ctx, after, client.MergeFrom(before)); err != nil {
		return fmt.Errorf("patch status for %s/%s: %w", after.GetNamespace(), after.GetName(), err)
	}
	return nil
}

func readyOverlayCapacity(ctx context.Context, c client.Client, namespace, clusterName string) (nodes, gpus int32, err error) {
	var pools forgev1alpha1.NodePoolList
	if err := c.List(ctx, &pools, client.InNamespace(namespace)); err != nil {
		return 0, 0, err
	}
	for i := range pools.Items {
		pool := &pools.Items[i]
		if pool.Spec.ClusterRef != clusterName {
			continue
		}
		nodes += pool.Status.ReadyReplicas
		gpus += pool.Status.ReadyReplicas * pool.Spec.GPU.Count
	}
	return nodes, gpus, nil
}
