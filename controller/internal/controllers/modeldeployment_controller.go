package controllers

import (
	"context"
	"fmt"
	"strings"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const modelDeploymentFinalizer = "forge.sunday.fun/workload-model"

type ModelDeploymentReconciler struct {
	client.Client
	Config Config
}

func (r *ModelDeploymentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	model := &forgev1alpha1.ModelDeployment{}
	if err := r.Get(ctx, req.NamespacedName, model); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !model.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, model)
	}
	if controllerutil.AddFinalizer(model, modelDeploymentFinalizer) {
		if err := r.Update(ctx, model); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := model.DeepCopy()
	profile := &forgev1alpha1.InferenceProfile{}
	if err := r.Get(ctx, types.NamespacedName{Name: model.Spec.ProfileRef}, profile); err != nil {
		if apierrors.IsNotFound(err) {
			model.Status.Phase = forgev1alpha1.PhasePending
			setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "ProfileNotFound", "referenced inference profile does not exist")
			return ctrl.Result{RequeueAfter: 2 * time.Second}, patchStatus(ctx, r.Client, before, model)
		}
		return ctrl.Result{}, err
	}
	if profile.Status.Phase != forgev1alpha1.PhaseReady {
		model.Status.Phase = forgev1alpha1.PhasePending
		setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "ProfileNotReady", "referenced inference profile is not ready")
		return ctrl.Result{RequeueAfter: 2 * time.Second}, patchStatus(ctx, r.Client, before, model)
	}
	clusterName := model.Spec.ClusterRef
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: clusterName}, cluster); err != nil {
		return ctrl.Result{}, err
	}
	replicas := model.Spec.Replicas
	if replicas < 1 {
		replicas = 1
	}
	readyNodes, readyGPUs, err := readyOverlayCapacity(ctx, r.Client, model.Namespace, cluster.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	requiredGPUs := replicas * profile.Spec.GPUsPerReplica
	if readyNodes < replicas || readyGPUs < requiredGPUs {
		model.Status.Phase = forgev1alpha1.PhasePending
		model.Status.ObservedGeneration = model.Generation
		setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionAccepted, metav1.ConditionTrue, "Valid", "model deployment accepted")
		setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "InsufficientCapacity", fmt.Sprintf("waiting for %d overlay nodes and %d GPUs; %d nodes and %d GPUs are ready", replicas, requiredGPUs, readyNodes, readyGPUs))
		return ctrl.Result{RequeueAfter: 2 * time.Second}, patchStatus(ctx, r.Client, before, model)
	}

	target, targetNamespace, err := workloadTarget(ctx, r.Client, r.Config.WorkloadClusterBackend, cluster)
	if err != nil {
		model.Status.Phase = forgev1alpha1.PhasePending
		setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "WorkloadAPIUnavailable", err.Error())
		return ctrl.Result{RequeueAfter: 3 * time.Second}, patchStatus(ctx, r.Client, before, model)
	}
	remote := target != r.Client
	backend, err := r.ensureBackendObject(ctx, target, targetNamespace, model, profile, replicas, !remote)
	if err != nil {
		return ctrl.Result{}, err
	}
	model.Status.BackendRef = backend.GetKind() + "/" + backend.GetName()
	model.Status.ObservedGeneration = model.Generation
	deployment, service, err := r.ensureLocalRuntime(ctx, target, targetNamespace, model, profile, replicas, !remote)
	if err != nil {
		return ctrl.Result{}, err
	}
	if profile.Spec.Engine == forgev1alpha1.EngineLLMD {
		if err := r.ensureLocalLLMDTopology(ctx, target, targetNamespace, model, service.Name, !remote); err != nil {
			return ctrl.Result{}, err
		}
	}
	model.Status.URL = fmt.Sprintf("http://%s.%s.svc:8080", service.Name, service.Namespace)
	model.Status.ReadyReplicas = deployment.Status.AvailableReplicas
	if deployment.Status.AvailableReplicas >= replicas {
		model.Status.Phase = forgev1alpha1.PhaseReady
		setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "RuntimeReady", "local inference runtime is ready")
	} else {
		model.Status.Phase = forgev1alpha1.PhaseProgressing
		setCondition(&model.Status.Conditions, model.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "RuntimeProgressing", "waiting for local inference runtime")
	}
	if err := patchStatus(ctx, r.Client, before, model); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
}

func (r *ModelDeploymentReconciler) ensureBackendObject(ctx context.Context, target client.Client, namespace string, model *forgev1alpha1.ModelDeployment, profile *forgev1alpha1.InferenceProfile, replicas int32, ownerReference bool) (*unstructured.Unstructured, error) {
	backend := &unstructured.Unstructured{}
	if profile.Spec.Engine == forgev1alpha1.EngineLLMD {
		backend.SetGroupVersionKind(schema.GroupVersionKind{Group: "serving.kserve.io", Version: "v1alpha1", Kind: "LLMInferenceService"})
	} else {
		backend.SetGroupVersionKind(schema.GroupVersionKind{Group: "serving.kserve.io", Version: "v1beta1", Kind: "InferenceService"})
	}
	key := types.NamespacedName{Namespace: namespace, Name: model.Name}
	if err := target.Get(ctx, key, backend); err == nil {
		return backend, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get KServe backend: %w", err)
	}
	backend.SetName(model.Name)
	backend.SetNamespace(namespace)
	backend.SetLabels(map[string]string{LabelManagedBy: ManagedByForge, "forge.sunday.fun/profile": profile.Name})
	if ownerReference {
		backend.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(model, forgev1alpha1.GroupVersion.WithKind("ModelDeployment"))})
	}
	if profile.Spec.Engine == forgev1alpha1.EngineLLMD {
		backend.Object["spec"] = map[string]any{
			"model":       map[string]any{"uri": model.Spec.ModelURI, "name": modelName(model.Spec.ModelURI)},
			"replicas":    int64(replicas),
			"parallelism": map[string]any{"tensor": int64(max32(profile.Spec.TensorParallelism, 1))},
			"template":    map[string]any{"containers": []any{map[string]any{"name": "main", "image": profile.Spec.Image}}},
			"router":      map[string]any{"gateway": map[string]any{}, "route": map[string]any{}, "scheduler": map[string]any{}},
		}
	} else {
		backend.Object["spec"] = map[string]any{
			"predictor": map[string]any{
				"minReplicas": int64(replicas),
				"maxReplicas": int64(replicas),
				"containers": []any{
					map[string]any{
						"name":  "predictor",
						"image": profile.Spec.Image,
						"env": []any{
							map[string]any{"name": "MODEL_URI", "value": model.Spec.ModelURI},
						},
					},
				},
			},
		}
	}
	if err := target.Create(ctx, backend); err != nil {
		return nil, fmt.Errorf("create %s: %w", backend.GetKind(), err)
	}
	return backend, nil
}

func (r *ModelDeploymentReconciler) ensureLocalRuntime(ctx context.Context, target client.Client, namespace string, model *forgev1alpha1.ModelDeployment, profile *forgev1alpha1.InferenceProfile, replicas int32, ownerReference bool) (*appsv1.Deployment, *corev1.Service, error) {
	name := localRuntimeName(model.Name)
	labels := map[string]string{"app.kubernetes.io/name": name, LabelManagedBy: ManagedByForge}
	mode := "predictive"
	if profile.Spec.Engine == forgev1alpha1.EngineLLMD {
		mode = "llm"
	}
	deployment := &appsv1.Deployment{}
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if err := target.Get(ctx, key, deployment); apierrors.IsNotFound(err) {
		deployment = &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:            "runtime",
								Image:           profile.Spec.Image,
								ImagePullPolicy: corev1.PullIfNotPresent,
								Command:         []string{"/forge-runtime-sim"},
								Args:            []string{"serve", "--mode", mode, "--model", model.Spec.ModelURI, "--port", "8080"},
								Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}},
								ReadinessProbe: &corev1.Probe{
									ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("http")}},
									InitialDelaySeconds: 1,
									PeriodSeconds:       2,
								},
							},
						},
					},
				},
			},
		}
		if ownerReference {
			deployment.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(model, forgev1alpha1.GroupVersion.WithKind("ModelDeployment"))}
		}
		if err := target.Create(ctx, deployment); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}
	service := &corev1.Service{}
	if err := target.Get(ctx, key, service); apierrors.IsNotFound(err) {
		service = &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels}, Spec: corev1.ServiceSpec{Selector: labels, Ports: []corev1.ServicePort{{Name: "http", Port: 8080, TargetPort: intstr.FromString("http")}}}}
		if ownerReference {
			service.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(model, forgev1alpha1.GroupVersion.WithKind("ModelDeployment"))}
		}
		if err := target.Create(ctx, service); err != nil {
			return nil, nil, err
		}
	} else if err != nil {
		return nil, nil, err
	}
	return deployment, service, nil
}

func (r *ModelDeploymentReconciler) ensureLocalLLMDTopology(ctx context.Context, target client.Client, namespace string, model *forgev1alpha1.ModelDeployment, serviceName string, ownerReference bool) error {
	pool := &unstructured.Unstructured{}
	pool.SetGroupVersionKind(schema.GroupVersionKind{Group: "inference.networking.k8s.io", Version: "v1", Kind: "InferencePool"})
	pool.SetName(model.Name)
	pool.SetNamespace(namespace)
	if err := target.Get(ctx, client.ObjectKeyFromObject(pool), pool); apierrors.IsNotFound(err) {
		pool.SetLabels(map[string]string{LabelManagedBy: ManagedByForge, "forge.sunday.fun/local-simulated": "true"})
		if ownerReference {
			pool.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(model, forgev1alpha1.GroupVersion.WithKind("ModelDeployment"))})
		}
		pool.Object["spec"] = map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/name": serviceName}}, "targetPorts": []any{map[string]any{"number": int64(8080)}}}
		if err := target.Create(ctx, pool); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute"})
	route.SetName(model.Name)
	route.SetNamespace(namespace)
	if err := target.Get(ctx, client.ObjectKeyFromObject(route), route); apierrors.IsNotFound(err) {
		route.SetLabels(map[string]string{LabelManagedBy: ManagedByForge, "forge.sunday.fun/local-simulated": "true"})
		if ownerReference {
			route.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(model, forgev1alpha1.GroupVersion.WithKind("ModelDeployment"))})
		}
		route.Object["spec"] = map[string]any{"rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": serviceName, "port": int64(8080)}}}}}
		if err := target.Create(ctx, route); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}

func backendReady(backend *unstructured.Unstructured) (bool, string) {
	url, _, _ := unstructured.NestedString(backend.Object, "status", "url")
	conditions, _, _ := unstructured.NestedSlice(backend.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if ok && condition["type"] == "Ready" && condition["status"] == "True" {
			return true, url
		}
	}
	return false, url
}

func localRuntimeName(name string) string {
	name = "model-" + strings.ToLower(name)
	if len(name) > 63 {
		return name[:63]
	}
	return name
}
func modelName(uri string) string {
	parts := strings.Split(strings.TrimSuffix(uri, "/"), "/")
	return parts[len(parts)-1]
}
func max32(value, fallback int32) int32 {
	if value < fallback {
		return fallback
	}
	return value
}

func (r *ModelDeploymentReconciler) reconcileDelete(ctx context.Context, model *forgev1alpha1.ModelDeployment) (ctrl.Result, error) {
	cluster := &forgev1alpha1.WorkloadCluster{}
	err := r.Get(ctx, types.NamespacedName{Namespace: model.Namespace, Name: model.Spec.ClusterRef}, cluster)
	if err == nil {
		target, namespace, targetErr := workloadTarget(ctx, r.Client, r.Config.WorkloadClusterBackend, cluster)
		if targetErr != nil {
			return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
		}
		objects := []client.Object{
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: localRuntimeName(model.Name)}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: localRuntimeName(model.Name)}},
		}
		for _, object := range objects {
			if err := target.Delete(ctx, object); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
		}
		for _, gvk := range []schema.GroupVersionKind{
			{Group: "serving.kserve.io", Version: "v1beta1", Kind: "InferenceService"},
			{Group: "serving.kserve.io", Version: "v1alpha1", Kind: "LLMInferenceService"},
			{Group: "inference.networking.k8s.io", Version: "v1", Kind: "InferencePool"},
			{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute"},
		} {
			object := &unstructured.Unstructured{}
			object.SetGroupVersionKind(gvk)
			object.SetNamespace(namespace)
			object.SetName(model.Name)
			if err := target.Delete(ctx, object); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsMethodNotSupported(err) {
				return ctrl.Result{}, err
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if controllerutil.RemoveFinalizer(model, modelDeploymentFinalizer) {
		return ctrl.Result{}, r.Update(ctx, model)
	}
	return ctrl.Result{}, nil
}

func (r *ModelDeploymentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&forgev1alpha1.ModelDeployment{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Complete(r)
}
