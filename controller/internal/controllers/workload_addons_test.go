package controllers

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRuntimeCRDsAnnotateProtectedAPIGroups(t *testing.T) {
	ctx := context.Background()
	kubeClient := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	if err := ensureRuntimeCRDs(ctx, kubeClient); err != nil {
		t.Fatal(err)
	}

	protected := getRuntimeCRD(t, ctx, kubeClient, "inferencepools.inference.networking.k8s.io")
	if got := protected.GetAnnotations()["api-approved.kubernetes.io"]; got != "unapproved, experimental-only" {
		t.Fatalf("approval annotation = %q", got)
	}
	unprotected := getRuntimeCRD(t, ctx, kubeClient, "trainjobs.trainer.kubeflow.org")
	if _, exists := unprotected.GetAnnotations()["api-approved.kubernetes.io"]; exists {
		t.Fatal("non-k8s.io CRD unexpectedly has an API approval annotation")
	}
}

func getRuntimeCRD(t *testing.T, ctx context.Context, kubeClient client.Client, name string) *unstructured.Unstructured {
	t.Helper()
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"})
	if err := kubeClient.Get(ctx, client.ObjectKey{Name: name}, crd); err != nil {
		t.Fatal(err)
	}
	return crd
}
