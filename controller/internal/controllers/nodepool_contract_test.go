package controllers

import (
	"os/exec"
	"strings"
	"testing"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKubernetesInstallCommandSupportsCommonLinuxPackageManagers(t *testing.T) {
	command := kubernetesInstallCommand("1.36")
	for _, expected := range []string{
		"command -v apt-get", "command -v dnf", "command -v yum",
		"command -v zypper", "command -v pacman", "command -v apk",
		"https://pkgs.k8s.io/core:/stable:/v1.36/deb/",
		"https://pkgs.k8s.io/core:/stable:/v1.36/rpm/",
	} {
		if !strings.Contains(command, expected) {
			t.Fatalf("Kubernetes install command does not contain %q:\n%s", expected, command)
		}
	}
	syntax := exec.Command("bash", "-n")
	syntax.Stdin = strings.NewReader(command)
	if output, err := syntax.CombinedOutput(); err != nil {
		t.Fatalf("Kubernetes install command is not valid shell: %v\n%s", err, output)
	}
}

func TestKubeletExtraArgsPermitLegacyCgroupHosts(t *testing.T) {
	args := kubeletExtraArgs()
	want := map[string]string{
		"provider-id":   "{{ forge_provider_id }}",
		"fail-cgroupv1": "false",
	}
	for _, raw := range args {
		arg, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("unexpected kubelet argument: %#v", raw)
		}
		name, _ := arg["name"].(string)
		value, _ := arg["value"].(string)
		if expected, found := want[name]; !found || expected != value {
			t.Fatalf("unexpected kubelet argument: %#v", arg)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("missing kubelet arguments: %#v", want)
	}
}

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
