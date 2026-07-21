package controllers

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	"github.com/sundayfun/forge/host-provider/internal/driver"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const provisionFinalizer = "infrastructure.cluster.x-k8s.io/host-provider"

type HostProvisionReconciler struct {
	client.Client
	Driver        driver.Driver
	HostClassRef  string
	AgentEndpoint string
	AgentCA       []byte
}

func (r *HostProvisionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	provision := &infrav1.HostProvision{}
	if err := r.Get(ctx, req.NamespacedName, provision); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if r.HostClassRef != "" && provision.Spec.HostClassRef != r.HostClassRef {
		return ctrl.Result{}, nil
	}
	if !provision.DeletionTimestamp.IsZero() {
		if err := r.Driver.Delete(ctx, req.Namespace+"-"+req.Name); err != nil {
			return ctrl.Result{}, err
		}
		if controllerutil.RemoveFinalizer(provision, provisionFinalizer) {
			return ctrl.Result{}, r.Update(ctx, provision)
		}
		return ctrl.Result{}, nil
	}
	if controllerutil.AddFinalizer(provision, provisionFinalizer) {
		if err := r.Update(ctx, provision); err != nil {
			return ctrl.Result{}, err
		}
	}
	bootstrap := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: provision.Namespace, Name: provision.Spec.BootstrapSecretRef.Name}, bootstrap); err != nil {
		return ctrl.Result{}, err
	}
	token := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: provision.Namespace, Name: provision.Spec.AgentTokenSecretRef.Name}, token); err != nil {
		return ctrl.Result{}, err
	}
	if provision.Status.Phase == "" {
		before := provision.DeepCopy()
		provision.Status.Phase = infrav1.HostProvisionProvisioning
		provision.Status.Message = "creating or starting the host"
		if err := r.Status().Patch(ctx, provision, client.MergeFrom(before)); err != nil {
			return ctrl.Result{}, err
		}
	}
	host, err := r.Driver.Ensure(ctx, driver.Request{Name: provision.Namespace + "-" + provision.Name, ProvisionRef: provision.Namespace + "/" + provision.Name, Resources: provision.Spec.Resources, BootstrapData: bootstrap.Data["value"], AgentEndpoint: r.AgentEndpoint, AgentToken: string(token.Data["token"]), AgentCA: r.AgentCA})
	before := provision.DeepCopy()
	if err != nil {
		provision.Status.Phase = infrav1.HostProvisionFailed
		provision.Status.Message = err.Error()
		if patchErr := r.Status().Patch(ctx, provision, client.MergeFrom(before)); patchErr != nil {
			return ctrl.Result{}, patchErr
		}
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	provision.Status.Phase = infrav1.HostProvisionRunning
	provision.Status.ProviderID = host.ProviderID
	provision.Status.Addresses = host.Addresses
	if provision.Status.LastHeartbeatTime == nil || time.Since(provision.Status.LastHeartbeatTime.Time) > 30*time.Second {
		provision.Status.Phase = infrav1.HostProvisionProvisioning
		provision.Status.Message = "host is running; waiting for the outbound host agent heartbeat"
	} else {
		provision.Status.Message = "host and outbound agent are healthy"
	}
	if err := r.Status().Patch(ctx, provision, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
}

func (r *HostProvisionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&infrav1.HostProvision{}).Complete(r)
}

type HostEndpointReconciler struct {
	client.Client
	mu        sync.Mutex
	processes map[string][]relayProcess
}

type relayProcess struct {
	command *exec.Cmd
	done    <-chan error
}

func NewHostEndpointReconciler(c client.Client) *HostEndpointReconciler {
	return &HostEndpointReconciler{Client: c, processes: map[string][]relayProcess{}}
}

func (r *HostEndpointReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	endpoint := &infrav1.HostEndpoint{}
	if err := r.Get(ctx, req.NamespacedName, endpoint); err != nil {
		if apierrors.IsNotFound(err) {
			r.stop(req.String())
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !endpoint.DeletionTimestamp.IsZero() {
		r.stop(req.String())
		return ctrl.Result{}, nil
	}
	service := &corev1.Service{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: endpoint.Namespace, Name: endpoint.Spec.ServiceRef.Name}, service); err != nil {
		if apierrors.IsNotFound(err) {
			before := endpoint.DeepCopy()
			endpoint.Status.Ready = false
			endpoint.Status.Message = "waiting for the Kamaji control-plane service"
			if patchErr := r.Status().Patch(ctx, endpoint, client.MergeFrom(before)); patchErr != nil {
				return ctrl.Result{}, patchErr
			}
			return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	r.mu.Lock()
	processes := r.processes[req.String()]
	running := len(processes) == len(endpoint.Spec.Ports)
	for _, process := range processes {
		select {
		case <-process.done:
			running = false
		default:
		}
	}
	r.mu.Unlock()
	if !running {
		r.stop(req.String())
		if err := r.start(endpoint); err != nil {
			return ctrl.Result{}, err
		}
	}
	before := endpoint.DeepCopy()
	endpoint.Status.Ready = true
	endpoint.Status.Message = "host relays are listening"
	if err := r.Status().Patch(ctx, endpoint, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

func (r *HostEndpointReconciler) start(endpoint *infrav1.HostEndpoint) error {
	key := types.NamespacedName{Namespace: endpoint.Namespace, Name: endpoint.Name}.String()
	processes := make([]relayProcess, 0, len(endpoint.Spec.Ports))
	for _, port := range endpoint.Spec.Ports {
		mapping := fmt.Sprintf("%d:%d", port.ListenPort, port.TargetPort)
		cmd := exec.Command("kubectl", "-n", endpoint.Namespace, "port-forward", "--address=0.0.0.0", "service/"+endpoint.Spec.ServiceRef.Name, mapping)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			for _, started := range processes {
				_ = started.command.Process.Kill()
			}
			return err
		}
		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
			close(done)
		}()
		processes = append(processes, relayProcess{command: cmd, done: done})
	}
	r.mu.Lock()
	r.processes[key] = processes
	r.mu.Unlock()
	return nil
}

func (r *HostEndpointReconciler) stop(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, cmd := range r.processes[key] {
		if cmd.command.Process != nil {
			_ = cmd.command.Process.Kill()
		}
	}
	delete(r.processes, key)
}
func (r *HostEndpointReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&infrav1.HostEndpoint{}).Complete(r)
}

func MarkHeartbeat(ctx context.Context, c client.Client, namespace, name string) error {
	provision := &infrav1.HostProvision{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, provision); err != nil {
		return err
	}
	before := provision.DeepCopy()
	now := metav1.Now()
	provision.Status.LastHeartbeatTime = &now
	return c.Status().Patch(ctx, provision, client.MergeFrom(before))
}
