package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	flannelNamespace = "kube-flannel"
	flannelVersion   = "v0.27.4"
)

// ensureWorkloadAddons installs the deliberately small local integration
// profile into a real workload cluster: Flannel plus API-only upstream CRDs.
// The simulator Deployments and Jobs are created per Forge workload.
func ensureWorkloadAddons(ctx context.Context, target client.Client, cluster *forgev1alpha1.WorkloadCluster) error {
	if err := ensureRuntimeCRDs(ctx, target); err != nil {
		return err
	}
	if err := createIfMissing(ctx, target, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: flannelNamespace, Labels: map[string]string{"pod-security.kubernetes.io/enforce": "privileged", LabelManagedBy: ManagedByForge}}}); err != nil {
		return err
	}
	if err := createIfMissing(ctx, target, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "flannel", Namespace: flannelNamespace}}); err != nil {
		return err
	}
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "forge-flannel"}, Rules: []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}},
		{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{""}, Resources: []string{"nodes/status"}, Verbs: []string{"patch"}},
	}}
	if err := createIfMissing(ctx, target, role); err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "forge-flannel"}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name}, Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "flannel", Namespace: flannelNamespace}}}
	if err := createIfMissing(ctx, target, binding); err != nil {
		return err
	}
	netConfig, _ := json.Marshal(map[string]any{"Network": podCIDR(cluster), "EnableNFTables": false, "Backend": map[string]any{"Type": "vxlan"}})
	cniConfig := `{
  "name": "cbr0",
  "cniVersion": "0.3.1",
  "plugins": [
    {"type": "flannel", "delegate": {"hairpinMode": true, "isDefaultGateway": true}},
    {"type": "portmap", "capabilities": {"portMappings": true}}
  ]
}`
	configMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kube-flannel-cfg", Namespace: flannelNamespace}, Data: map[string]string{"cni-conf.json": cniConfig, "net-conf.json": string(netConfig)}}
	if err := createIfMissing(ctx, target, configMap); err != nil {
		return err
	}
	labels := map[string]string{"app": "flannel", "k8s-app": "flannel", LabelManagedBy: ManagedByForge}
	return createIfMissing(ctx, target, flannelDaemonSet(labels, configMap.Name))
}

func flannelDaemonSet(labels map[string]string, configMapName string) *appsv1.DaemonSet {
	privileged := true
	hostPathDir := corev1.HostPathDirectory
	hostPathDirOrCreate := corev1.HostPathDirectoryOrCreate
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "kube-flannel-ds", Namespace: flannelNamespace, Labels: labels},
		Spec: appsv1.DaemonSetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "flannel"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					HostNetwork:        true,
					PriorityClassName:  "system-node-critical",
					ServiceAccountName: "flannel",
					Tolerations:        []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
					InitContainers: []corev1.Container{
						{
							Name:         "install-cni-plugin",
							Image:        "docker.io/flannel/flannel-cni-plugin:v1.7.1-flannel1",
							Command:      []string{"cp"},
							Args:         []string{"-f", "/flannel", "/opt/cni/bin/flannel"},
							VolumeMounts: []corev1.VolumeMount{{Name: "cni-plugin", MountPath: "/opt/cni/bin"}},
						},
						{
							Name:         "install-cni",
							Image:        "docker.io/flannel/flannel:" + flannelVersion,
							Command:      []string{"cp"},
							Args:         []string{"-f", "/etc/kube-flannel/cni-conf.json", "/etc/cni/net.d/10-flannel.conflist"},
							VolumeMounts: []corev1.VolumeMount{{Name: "cni", MountPath: "/etc/cni/net.d"}, {Name: "flannel-cfg", MountPath: "/etc/kube-flannel/"}},
						},
					},
					Containers: []corev1.Container{{
						Name:            "kube-flannel",
						Image:           "docker.io/flannel/flannel:" + flannelVersion,
						Command:         []string{"/opt/bin/flanneld"},
						Args:            []string{"--ip-masq", "--kube-subnet-mgr"},
						SecurityContext: &corev1.SecurityContext{Privileged: &privileged, Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"NET_ADMIN", "NET_RAW"}}},
						VolumeMounts:    []corev1.VolumeMount{{Name: "run", MountPath: "/run/flannel"}, {Name: "flannel-cfg", MountPath: "/etc/kube-flannel/"}, {Name: "xtables-lock", MountPath: "/run/xtables.lock"}},
						ReadinessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"/bin/sh", "-c", "test -f /run/flannel/subnet.env"}}}, InitialDelaySeconds: 5, PeriodSeconds: 5, TimeoutSeconds: 3, SuccessThreshold: 1, FailureThreshold: 5},
					}},
					Volumes: []corev1.Volume{
						{Name: "run", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/run/flannel", Type: &hostPathDirOrCreate}}},
						{Name: "cni-plugin", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/opt/cni/bin", Type: &hostPathDir}}},
						{Name: "cni", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/etc/cni/net.d", Type: &hostPathDir}}},
						{Name: "flannel-cfg", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: configMapName}}}},
						{Name: "xtables-lock", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/run/xtables.lock", Type: fileOrCreate()}}},
					},
				},
			},
		},
	}
}

func ensureRuntimeCRDs(ctx context.Context, target client.Client) error {
	definitions := []struct {
		name, group, version, kind, plural string
	}{
		{"trainjobs.trainer.kubeflow.org", "trainer.kubeflow.org", "v1alpha1", "TrainJob", "trainjobs"},
		{"inferenceservices.serving.kserve.io", "serving.kserve.io", "v1beta1", "InferenceService", "inferenceservices"},
		{"llminferenceservices.serving.kserve.io", "serving.kserve.io", "v1alpha1", "LLMInferenceService", "llminferenceservices"},
		{"inferencepools.inference.networking.k8s.io", "inference.networking.k8s.io", "v1", "InferencePool", "inferencepools"},
		{"httproutes.gateway.networking.k8s.io", "gateway.networking.k8s.io", "v1", "HTTPRoute", "httproutes"},
	}
	for _, definition := range definitions {
		crd := &unstructured.Unstructured{}
		crd.SetGroupVersionKind(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"})
		crd.SetName(definition.name)
		if strings.HasSuffix(definition.group, ".k8s.io") {
			crd.SetAnnotations(map[string]string{"api-approved.kubernetes.io": "unapproved, experimental-only"})
		}
		crd.Object["spec"] = map[string]any{
			"group":    definition.group,
			"scope":    "Namespaced",
			"names":    map[string]any{"kind": definition.kind, "listKind": definition.kind + "List", "plural": definition.plural, "singular": definition.plural[:len(definition.plural)-1]},
			"versions": []any{map[string]any{"name": definition.version, "served": true, "storage": true, "schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}, "subresources": map[string]any{"status": map[string]any{}}}},
		}
		if err := createIfMissing(ctx, target, crd); err != nil {
			return fmt.Errorf("install workload CRD %s: %w", definition.name, err)
		}
	}
	return nil
}

func createIfMissing(ctx context.Context, target client.Client, object client.Object) error {
	if err := target.Create(ctx, object); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

func fileOrCreate() *corev1.HostPathType {
	value := corev1.HostPathFileOrCreate
	return &value
}
