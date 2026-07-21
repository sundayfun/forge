package controllers

import (
	"testing"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestForgeMachineTemplateCarriesPlacementContract(t *testing.T) {
	pool := &forgev1alpha1.NodePool{Spec: forgev1alpha1.NodePoolSpec{
		HostClassRef: "baremetal-nvidia",
		Selector: metav1.LabelSelector{
			MatchLabels: map[string]string{"site": "lab-a"},
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: "rack", Operator: metav1.LabelSelectorOpIn, Values: []string{"rack-1"},
			}},
		},
		Resources: forgev1alpha1.NodePoolResourceSpec{CPUs: 16, Memory: "128Gi", Disk: "1Ti", Architecture: "amd64"},
		GPU:       forgev1alpha1.NodePoolGPUSpec{Count: 1},
	}}

	spec, err := forgeMachineTemplateSpec(pool, &forgev1alpha1.WorkloadCluster{Spec: forgev1alpha1.WorkloadClusterSpec{Purpose: forgev1alpha1.PurposeTraining}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := unstructured.NestedString(spec, "template", "spec", "hostClassRef"); got != "baremetal-nvidia" {
		t.Fatalf("hostClassRef = %q", got)
	}
	if got, _, _ := unstructured.NestedString(spec, "template", "spec", "selector", "matchLabels", "site"); got != "lab-a" {
		t.Fatalf("selector site = %q", got)
	}
	if got, _, _ := unstructured.NestedInt64(spec, "template", "spec", "resources", "gpuCount"); got != 1 {
		t.Fatalf("gpuCount = %d", got)
	}
}

func TestCAPIReferenceUsesContractGroup(t *testing.T) {
	ref := capiReference("infrastructure.cluster.x-k8s.io", "ForgeMachineTemplate", "workers")
	if ref["apiGroup"] != "infrastructure.cluster.x-k8s.io" || ref["kind"] != "ForgeMachineTemplate" || ref["name"] != "workers" {
		t.Fatalf("unexpected CAPI reference: %#v", ref)
	}
	if _, found := ref["apiVersion"]; found {
		t.Fatalf("CAPI v1beta2 reference must not include apiVersion: %#v", ref)
	}
	if _, found := ref["namespace"]; found {
		t.Fatalf("CAPI v1beta2 reference must not include namespace: %#v", ref)
	}
}
