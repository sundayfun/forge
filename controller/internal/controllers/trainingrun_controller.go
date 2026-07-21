package controllers

import (
	"context"
	"fmt"
	"strings"
	"time"

	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const trainingRunFinalizer = "forge.sunday.fun/workload-training"

type TrainingRunReconciler struct {
	client.Client
	Config Config
}

func (r *TrainingRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	run := &forgev1alpha1.TrainingRun{}
	if err := r.Get(ctx, req.NamespacedName, run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !run.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, run)
	}
	if controllerutil.AddFinalizer(run, trainingRunFinalizer) {
		if err := r.Update(ctx, run); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := run.DeepCopy()
	clusterName := run.Spec.ClusterRef
	cluster := &forgev1alpha1.WorkloadCluster{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: run.Namespace, Name: clusterName}, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			run.Status.Phase = forgev1alpha1.PhasePending
			setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "ClusterNotFound", "training workload cluster does not exist")
			return ctrl.Result{RequeueAfter: 2 * time.Second}, patchStatus(ctx, r.Client, before, run)
		}
		return ctrl.Result{}, err
	}
	requiredNodes := run.Spec.Nodes
	if requiredNodes < 1 {
		requiredNodes = 1
	}
	readyNodes, readyGPUs, err := readyOverlayCapacity(ctx, r.Client, run.Namespace, cluster.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	requiredGPUs := requiredNodes * run.Spec.GPUsPerNode
	if readyNodes < requiredNodes || readyGPUs < requiredGPUs {
		run.Status.Phase = forgev1alpha1.PhasePending
		run.Status.ObservedGeneration = run.Generation
		setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionAccepted, metav1.ConditionTrue, "Valid", "training run accepted")
		setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "InsufficientCapacity", fmt.Sprintf("waiting for %d overlay nodes and %d GPUs; %d nodes and %d GPUs are ready", requiredNodes, requiredGPUs, readyNodes, readyGPUs))
		return ctrl.Result{RequeueAfter: 2 * time.Second}, patchStatus(ctx, r.Client, before, run)
	}

	target, targetNamespace, err := workloadTarget(ctx, r.Client, r.Config.WorkloadClusterBackend, cluster)
	if err != nil {
		run.Status.Phase = forgev1alpha1.PhasePending
		setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "WorkloadAPIUnavailable", err.Error())
		return ctrl.Result{RequeueAfter: 3 * time.Second}, patchStatus(ctx, r.Client, before, run)
	}
	remote := target != r.Client
	if err := r.ensureTrainJob(ctx, target, targetNamespace, run, requiredNodes, !remote); err != nil {
		if r.Config.WorkloadClusterBackend != "local" {
			return ctrl.Result{}, err
		}
		setCondition(&run.Status.Conditions, run.Generation, "UpstreamIntent", metav1.ConditionFalse, "LocalIntentSkipped", "the optional local TrainJob intent was rejected: "+err.Error())
	} else {
		setCondition(&run.Status.Conditions, run.Generation, "UpstreamIntent", metav1.ConditionTrue, "TrainJobCreated", "Kubeflow TrainJob intent is present in the workload cluster")
	}

	job, err := r.ensureLocalJob(ctx, target, targetNamespace, run, !remote)
	if err != nil {
		return ctrl.Result{}, err
	}
	run.Status.BackendRef = "Job/" + job.Name
	run.Status.ArtifactURI = run.Spec.OutputURI
	run.Status.ObservedGeneration = run.Generation
	if job.Status.StartTime != nil {
		run.Status.StartTime = job.Status.StartTime.DeepCopy()
	}
	switch {
	case job.Status.Succeeded > 0:
		run.Status.Phase = forgev1alpha1.PhaseSucceeded
		if job.Status.CompletionTime != nil {
			run.Status.CompletionTime = job.Status.CompletionTime.DeepCopy()
		}
		setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionReady, metav1.ConditionTrue, "Completed", "training job completed and published its artifact")
	case job.Status.Failed > 0:
		run.Status.Phase = forgev1alpha1.PhaseFailed
		setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionFailed, metav1.ConditionTrue, "JobFailed", "training job failed")
	default:
		run.Status.Phase = forgev1alpha1.PhaseProgressing
		setCondition(&run.Status.Conditions, run.Generation, forgev1alpha1.ConditionReady, metav1.ConditionFalse, "JobRunning", "training job is running")
	}
	if err := patchStatus(ctx, r.Client, before, run); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
}

func (r *TrainingRunReconciler) ensureTrainJob(ctx context.Context, target client.Client, namespace string, run *forgev1alpha1.TrainingRun, nodes int32, ownerReference bool) error {
	trainJob := &unstructured.Unstructured{}
	trainJob.SetGroupVersionKind(schema.GroupVersionKind{Group: "trainer.kubeflow.org", Version: "v1alpha1", Kind: "TrainJob"})
	key := types.NamespacedName{Namespace: namespace, Name: run.Name}
	if err := target.Get(ctx, key, trainJob); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get TrainJob: %w", err)
	}
	runtimeRef := run.Spec.RuntimeRef
	if runtimeRef == "" {
		runtimeRef = "torch-distributed"
	}
	trainJob.SetName(run.Name)
	trainJob.SetNamespace(namespace)
	trainJob.SetLabels(map[string]string{LabelManagedBy: ManagedByForge})
	if ownerReference {
		trainJob.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(run, forgev1alpha1.GroupVersion.WithKind("TrainingRun"))})
	}
	trainJob.Object["spec"] = map[string]any{
		"runtimeRef": map[string]any{"name": runtimeRef, "kind": "ClusterTrainingRuntime", "apiGroup": "trainer.kubeflow.org"},
		"trainer": map[string]any{
			"numNodes": int64(nodes),
			"image":    run.Spec.Image,
			"command":  stringSliceToAny(run.Spec.Command),
			"args":     stringSliceToAny(run.Spec.Args),
		},
	}
	return target.Create(ctx, trainJob)
}

func (r *TrainingRunReconciler) ensureLocalJob(ctx context.Context, target client.Client, namespace string, run *forgev1alpha1.TrainingRun, ownerReference bool) (*batchv1.Job, error) {
	name := "train-" + run.Name
	job := &batchv1.Job{}
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if err := target.Get(ctx, key, job); err == nil {
		return job, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}
	command := append([]string(nil), run.Spec.Command...)
	args := append([]string(nil), run.Spec.Args...)
	image := run.Spec.Image
	if image == "" {
		image = r.Config.RuntimeImage
	}
	if len(command) == 0 {
		command = []string{"/forge-runtime-sim"}
		artifactPath := strings.TrimSuffix(r.Config.ArtifactBaseURL, "/") + "/" + run.Namespace + "/" + run.Name
		args = []string{"train", "--run", run.Name, "--artifact-url", artifactPath}
	}
	env := make([]corev1.EnvVar, 0, len(run.Spec.Env))
	for key, value := range run.Spec.Env {
		env = append(env, corev1.EnvVar{Name: key, Value: value})
	}
	backoff := int32(0)
	job = &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace,
			Labels: map[string]string{LabelManagedBy: ManagedByForge, LabelWorkloadCluster: run.Spec.ClusterRef},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: &backoff,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": name, LabelManagedBy: ManagedByForge}},
				Spec:       corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "trainer", Image: image, ImagePullPolicy: corev1.PullIfNotPresent, Command: command, Args: args, Env: env}}},
			},
		},
	}
	if ownerReference {
		job.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(run, forgev1alpha1.GroupVersion.WithKind("TrainingRun"))}
	}
	if run.Spec.Deadline != nil {
		seconds := int64(run.Spec.Deadline.Duration.Seconds())
		job.Spec.ActiveDeadlineSeconds = &seconds
	}
	if err := target.Create(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

func (r *TrainingRunReconciler) reconcileDelete(ctx context.Context, run *forgev1alpha1.TrainingRun) (ctrl.Result, error) {
	cluster := &forgev1alpha1.WorkloadCluster{}
	err := r.Get(ctx, types.NamespacedName{Namespace: run.Namespace, Name: run.Spec.ClusterRef}, cluster)
	if err == nil {
		target, namespace, targetErr := workloadTarget(ctx, r.Client, r.Config.WorkloadClusterBackend, cluster)
		if targetErr != nil {
			return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
		}
		trainJob := &unstructured.Unstructured{}
		trainJob.SetGroupVersionKind(schema.GroupVersionKind{Group: "trainer.kubeflow.org", Version: "v1alpha1", Kind: "TrainJob"})
		trainJob.SetNamespace(namespace)
		trainJob.SetName(run.Name)
		if err := target.Delete(ctx, trainJob); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "train-" + run.Name}}
		if err := target.Delete(ctx, job); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	} else if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	if controllerutil.RemoveFinalizer(run, trainingRunFinalizer) {
		return ctrl.Result{}, r.Update(ctx, run)
	}
	return ctrl.Result{}, nil
}

func stringSliceToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func (r *TrainingRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&forgev1alpha1.TrainingRun{}).
		Owns(&batchv1.Job{}).
		Complete(r)
}
