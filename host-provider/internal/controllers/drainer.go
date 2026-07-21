package controllers

import (
	"context"
	"fmt"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type KubernetesDrainer struct {
	Client client.Client
}

func (d *KubernetesDrainer) Drain(ctx context.Context, provision *infrav1.HostProvision, providerID string) (bool, error) {
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := d.Client.Get(ctx, types.NamespacedName{Namespace: provision.Namespace, Name: provision.Spec.ClusterName}, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}
	var raw []byte
	for _, name := range []string{cluster.Name + "-kubeconfig", cluster.Name + "-admin-kubeconfig"} {
		secret := &corev1.Secret{}
		if err := d.Client.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: name}, secret); err == nil {
			raw = secret.Data["value"]
			if len(raw) == 0 {
				raw = secret.Data["kubeconfig"]
			}
			if len(raw) > 0 {
				break
			}
		}
	}
	if len(raw) == 0 {
		return false, fmt.Errorf("internal workload kubeconfig is unavailable")
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		return false, err
	}
	remote, err := kubernetes.NewForConfig(config)
	if err != nil {
		return false, err
	}
	nodes, err := remote.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	var node *corev1.Node
	for i := range nodes.Items {
		if nodes.Items[i].Spec.ProviderID == providerID {
			node = &nodes.Items[i]
			break
		}
	}
	if node == nil {
		return true, nil
	}
	if !node.Spec.Unschedulable {
		copy := node.DeepCopy()
		copy.Spec.Unschedulable = true
		if _, err := remote.CoreV1().Nodes().Update(ctx, copy, metav1.UpdateOptions{}); err != nil {
			return false, err
		}
	}
	pods, err := remote.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node.Name).String()})
	if err != nil {
		return false, err
	}
	pending := false
	for i := range pods.Items {
		pod := &pods.Items[i]
		if isDrainExempt(pod) {
			continue
		}
		pending = true
		err := remote.PolicyV1().Evictions(pod.Namespace).Evict(ctx, &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: pod.Name, Namespace: pod.Namespace}, DeleteOptions: &metav1.DeleteOptions{GracePeriodSeconds: ptrInt64(30)}})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsTooManyRequests(err) {
			return false, err
		}
	}
	return !pending, nil
}

func isDrainExempt(pod *corev1.Pod) bool {
	if pod.Annotations[corev1.MirrorPodAnnotationKey] != "" {
		return true
	}
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "DaemonSet" {
			return true
		}
	}
	return false
}

func ptrInt64(value int64) *int64 { return &value }
