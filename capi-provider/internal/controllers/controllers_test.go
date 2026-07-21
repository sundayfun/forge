package controllers

import (
	"testing"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestNewHostProvisionCarriesPlacementContract(t *testing.T) {
	machine := &infrav1.ForgeMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "machine-1", Namespace: "forge-acme"},
		Spec: infrav1.ForgeMachineSpec{
			HostClassRef: "baremetal-nvidia",
			Selector:     metav1.LabelSelector{MatchLabels: map[string]string{"site": "lab-a"}},
			Resources:    infrav1.MachineResources{CPUs: 16, Memory: "128Gi", Disk: "1Ti", GPUCount: 1},
		},
	}

	provision := newHostProvision(machine, "capi-machine-1", "bootstrap-1", "training", "token-1")
	if provision.Spec.HostClassRef != machine.Spec.HostClassRef || provision.Spec.Selector.MatchLabels["site"] != "lab-a" {
		t.Fatalf("placement contract was not propagated: %#v", provision.Spec)
	}
	provision.Spec.Selector.MatchLabels["site"] = "lab-b"
	if machine.Spec.Selector.MatchLabels["site"] != "lab-a" {
		t.Fatal("HostProvision selector aliases ForgeMachine selector")
	}
}
