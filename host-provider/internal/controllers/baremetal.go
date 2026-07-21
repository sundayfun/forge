package controllers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
	infrav1 "github.com/sundayfun/forge/capi-provider/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apiMeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const bareMetalFinalizer = "infrastructure.cluster.x-k8s.io/baremetal-host-provider"

type HostDrainer interface {
	Drain(context.Context, *infrav1.HostProvision, string) (bool, error)
}

type NoopDrainer struct{}

func (NoopDrainer) Drain(context.Context, *infrav1.HostProvision, string) (bool, error) {
	return true, nil
}

type BareMetalHostProvisionReconciler struct {
	client.Client
	Drainer          HostDrainer
	HeartbeatTimeout time.Duration
	OperationTimeout time.Duration
	Now              func() time.Time
}

func (r *BareMetalHostProvisionReconciler) defaults() {
	if r.Drainer == nil {
		r.Drainer = NoopDrainer{}
	}
	if r.HeartbeatTimeout == 0 {
		r.HeartbeatTimeout = time.Minute
	}
	if r.OperationTimeout == 0 {
		r.OperationTimeout = 15 * time.Minute
	}
	if r.Now == nil {
		r.Now = time.Now
	}
}

func (r *BareMetalHostProvisionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.defaults()
	provision := &infrav1.HostProvision{}
	if err := r.Get(ctx, req.NamespacedName, provision); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	hostClass := &forgev1alpha1.HostClass{}
	if err := r.Get(ctx, types.NamespacedName{Name: provision.Spec.HostClassRef}, hostClass); err != nil {
		if apierrors.IsNotFound(err) {
			return r.pending(ctx, provision, "HostClassNotFound", "referenced HostClass does not exist")
		}
		return ctrl.Result{}, err
	}
	if hostClass.Spec.Driver != forgev1alpha1.HostDriverBareMetal {
		return ctrl.Result{}, nil
	}
	if provision.Annotations[agentv1.ForceDetachAnnotation] == "true" {
		return r.forceDetach(ctx, provision)
	}
	if !provision.DeletionTimestamp.IsZero() {
		return r.delete(ctx, provision)
	}
	if controllerutil.AddFinalizer(provision, bareMetalFinalizer) {
		if err := r.Update(ctx, provision); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}
	node, err := r.assignedNode(ctx, provision)
	if err != nil {
		return ctrl.Result{}, err
	}
	if node == nil {
		node, reason, message, err := r.selectAndClaim(ctx, provision, hostClass)
		if err != nil {
			return ctrl.Result{}, err
		}
		if node == nil {
			return r.pending(ctx, provision, reason, message)
		}
		if err := r.bindProvision(ctx, provision, node); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}
	if !r.agentFresh(node) {
		if r.operationTimedOut(node) {
			return r.quarantine(ctx, provision, node, "OperationTimeout", "host operation exceeded 15 minutes while the agent was offline")
		}
		return r.pending(ctx, provision, "AgentOffline", "assigned GPU node agent heartbeat is stale")
	}
	if node.Status.Phase == forgev1alpha1.NodePhaseQuarantined {
		return r.failed(ctx, provision, "NodeQuarantined", "assigned GPU node is quarantined")
	}
	if node.Status.ActiveOperation == nil {
		return r.issueOperation(ctx, provision, node, forgev1alpha1.NodeOperationPrepare)
	}
	if r.operationTimedOut(node) {
		return r.quarantine(ctx, provision, node, "OperationTimeout", "host operation exceeded 15 minutes")
	}
	if err := r.mirrorOperation(ctx, provision, node); err != nil {
		return ctrl.Result{}, err
	}
	switch node.Status.ActiveOperation.State {
	case forgev1alpha1.NodeOperationFailed:
		return r.quarantine(ctx, provision, node, "OperationFailed", node.Status.ActiveOperation.Message)
	case forgev1alpha1.NodeOperationSucceeded:
		switch node.Status.ActiveOperation.Type {
		case forgev1alpha1.NodeOperationPrepare:
			return r.issueOperation(ctx, provision, node, forgev1alpha1.NodeOperationJoin)
		case forgev1alpha1.NodeOperationJoin:
			return r.markReady(ctx, provision, node)
		}
	}
	return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
}

func (r *BareMetalHostProvisionReconciler) selectAndClaim(ctx context.Context, provision *infrav1.HostProvision, hostClass *forgev1alpha1.HostClass) (*forgev1alpha1.GPUNode, string, string, error) {
	var nodes forgev1alpha1.GPUNodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, "", "", err
	}
	if len(nodes.Items) == 0 {
		return nil, "NoInventory", "no GPU nodes are registered", nil
	}
	selector, err := combinedSelector(hostClass.Spec.InventorySelector, &provision.Spec.Selector)
	if err != nil {
		return nil, "InvalidSelector", err.Error(), nil
	}
	sort.Slice(nodes.Items, func(i, j int) bool { return nodes.Items[i].Name < nodes.Items[j].Name })
	selectorMatches, offline, insufficient := 0, 0, 0
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if !selector.Matches(labels.Set(node.Spec.PlacementLabels)) {
			continue
		}
		selectorMatches++
		if !nodeEnabledForAssignment(node) || node.Status.Phase != forgev1alpha1.NodePhaseFree || node.Status.Assignment != nil {
			continue
		}
		if !r.agentFresh(node) {
			offline++
			continue
		}
		if !meetsResources(node, provision.Spec.Resources) {
			insufficient++
			continue
		}
		node.Status.Phase = forgev1alpha1.NodePhaseReserved
		node.Status.Assignment = &forgev1alpha1.NodeAssignment{
			Namespace: provision.Namespace, ClusterName: provision.Spec.ClusterName,
			NodePoolName:     provision.Labels["forge.sunday.fun/node-pool"],
			HostProvisionRef: provision.Name, HostProvisionUID: string(provision.UID),
			Purpose: forgev1alpha1.ClusterPurpose(provision.Labels["forge.sunday.fun/purpose"]),
		}
		if err := r.Status().Update(ctx, node); err != nil {
			if apierrors.IsConflict(err) {
				return nil, "ClaimConflict", "another reconciler claimed the selected GPU node", nil
			}
			return nil, "", "", err
		}
		return node, "", "", nil
	}
	switch {
	case selectorMatches == 0:
		return nil, "SelectorMismatch", "no GPU node matches the HostClass and NodePool selectors", nil
	case offline > 0:
		return nil, "AgentOffline", "matching GPU node inventory is offline", nil
	case insufficient > 0:
		return nil, "InsufficientCapacity", "matching GPU nodes do not meet CPU, memory, disk, architecture, or NVIDIA GPU requirements", nil
	default:
		return nil, "NoFreeNodes", "matching GPU nodes are already assigned, disabled, or quarantined", nil
	}
}

func (r *BareMetalHostProvisionReconciler) assignedNode(ctx context.Context, provision *infrav1.HostProvision) (*forgev1alpha1.GPUNode, error) {
	if provision.Status.GPUNodeRef != "" {
		node := &forgev1alpha1.GPUNode{}
		if err := r.Get(ctx, types.NamespacedName{Name: provision.Status.GPUNodeRef}, node); err == nil {
			if assignmentMatches(node.Status.Assignment, provision) {
				return node, nil
			}
		} else if !apierrors.IsNotFound(err) {
			return nil, err
		}
	}
	var nodes forgev1alpha1.GPUNodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, err
	}
	for i := range nodes.Items {
		if assignmentMatches(nodes.Items[i].Status.Assignment, provision) {
			return &nodes.Items[i], nil
		}
	}
	return nil, nil
}

func (r *BareMetalHostProvisionReconciler) bindProvision(ctx context.Context, provision *infrav1.HostProvision, node *forgev1alpha1.GPUNode) error {
	before := provision.DeepCopy()
	provision.Status.GPUNodeRef = node.Name
	provision.Status.ProviderID = "forge://baremetal/" + node.Name
	provision.Status.LastHeartbeatTime = node.Status.LastHeartbeatTime
	provision.Status.Phase = infrav1.HostProvisionProvisioning
	provision.Status.Message = "GPU node reserved"
	setHostCondition(provision, metav1.ConditionFalse, "Reserved", "GPU node reserved; preparing host")
	return r.Status().Patch(ctx, provision, client.MergeFrom(before))
}

func (r *BareMetalHostProvisionReconciler) issueOperation(ctx context.Context, provision *infrav1.HostProvision, node *forgev1alpha1.GPUNode, operationType forgev1alpha1.NodeOperationType) (ctrl.Result, error) {
	id, err := operationID()
	if err != nil {
		return ctrl.Result{}, err
	}
	now := metav1.NewTime(r.Now().UTC())
	beforeNode := node.DeepCopy()
	node.Status.ActiveOperation = &forgev1alpha1.NodeOperationStatus{ID: id, Type: operationType, State: forgev1alpha1.NodeOperationPending, StartedAt: &now, LastUpdatedTime: &now}
	switch operationType {
	case forgev1alpha1.NodeOperationPrepare:
		node.Status.Phase = forgev1alpha1.NodePhasePreparing
	case forgev1alpha1.NodeOperationJoin:
		node.Status.Phase = forgev1alpha1.NodePhaseJoining
	case forgev1alpha1.NodeOperationCleanup:
		node.Status.Phase = forgev1alpha1.NodePhaseCleaning
	}
	if err := r.Status().Patch(ctx, node, client.MergeFrom(beforeNode)); err != nil {
		return ctrl.Result{}, err
	}
	before := provision.DeepCopy()
	provision.Status.OperationID = id
	provision.Status.OperationType = infrav1.HostOperationType(operationType)
	provision.Status.OperationState = infrav1.HostOperationPending
	provision.Status.OperationStartedAt = &now
	provision.Status.OperationUpdatedAt = &now
	if operationType == forgev1alpha1.NodeOperationCleanup {
		provision.Status.Phase = infrav1.HostProvisionDeleting
	} else {
		provision.Status.Phase = infrav1.HostProvisionProvisioning
	}
	provision.Status.Message = strings.ToLower(string(operationType)) + " operation pending"
	if err := r.Status().Patch(ctx, provision, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
}

func (r *BareMetalHostProvisionReconciler) mirrorOperation(ctx context.Context, provision *infrav1.HostProvision, node *forgev1alpha1.GPUNode) error {
	op := node.Status.ActiveOperation
	before := provision.DeepCopy()
	provision.Status.OperationID = op.ID
	provision.Status.OperationType = infrav1.HostOperationType(op.Type)
	provision.Status.OperationState = infrav1.HostOperationState(op.State)
	provision.Status.OperationStartedAt = op.StartedAt
	provision.Status.OperationUpdatedAt = op.LastUpdatedTime
	provision.Status.LastHeartbeatTime = node.Status.LastHeartbeatTime
	provision.Status.Message = truncateMessage(op.Message)
	return r.Status().Patch(ctx, provision, client.MergeFrom(before))
}

func (r *BareMetalHostProvisionReconciler) markReady(ctx context.Context, provision *infrav1.HostProvision, node *forgev1alpha1.GPUNode) (ctrl.Result, error) {
	beforeNode := node.DeepCopy()
	node.Status.Phase = forgev1alpha1.NodePhaseReady
	if err := r.Status().Patch(ctx, node, client.MergeFrom(beforeNode)); err != nil {
		return ctrl.Result{}, err
	}
	before := provision.DeepCopy()
	provision.Status.Phase = infrav1.HostProvisionRunning
	provision.Status.ProviderID = "forge://baremetal/" + node.Name
	provision.Status.Addresses = nodeAddresses(node)
	provision.Status.LastHeartbeatTime = node.Status.LastHeartbeatTime
	provision.Status.Message = "bare-metal host joined the workload cluster"
	setHostCondition(provision, metav1.ConditionTrue, "HostReady", provision.Status.Message)
	if err := r.Status().Patch(ctx, provision, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

func (r *BareMetalHostProvisionReconciler) delete(ctx context.Context, provision *infrav1.HostProvision) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(provision, bareMetalFinalizer) {
		return ctrl.Result{}, nil
	}
	node, err := r.assignedNode(ctx, provision)
	if err != nil {
		return ctrl.Result{}, err
	}
	if node == nil {
		controllerutil.RemoveFinalizer(provision, bareMetalFinalizer)
		return ctrl.Result{}, r.Update(ctx, provision)
	}
	if node.Status.Phase == forgev1alpha1.NodePhaseQuarantined {
		return r.failed(ctx, provision, "CleanupBlocked", "quarantined GPU node requires repair or force detach")
	}
	if !r.agentFresh(node) {
		return r.pending(ctx, provision, "AgentOffline", "cleanup is blocked while the assigned GPU node agent is offline")
	}
	if node.Status.Phase == forgev1alpha1.NodePhaseReady || node.Status.Phase == forgev1alpha1.NodePhaseDraining {
		if node.Status.Phase != forgev1alpha1.NodePhaseDraining {
			before := node.DeepCopy()
			node.Status.Phase = forgev1alpha1.NodePhaseDraining
			if err := r.Status().Patch(ctx, node, client.MergeFrom(before)); err != nil {
				return ctrl.Result{}, err
			}
		}
		drained, err := r.Drainer.Drain(ctx, provision, "forge://baremetal/"+node.Name)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !drained {
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
	}
	if node.Status.ActiveOperation == nil || node.Status.ActiveOperation.Type != forgev1alpha1.NodeOperationCleanup {
		return r.issueOperation(ctx, provision, node, forgev1alpha1.NodeOperationCleanup)
	}
	if r.operationTimedOut(node) {
		return r.quarantine(ctx, provision, node, "CleanupTimeout", "cleanup operation exceeded 15 minutes")
	}
	if err := r.mirrorOperation(ctx, provision, node); err != nil {
		return ctrl.Result{}, err
	}
	switch node.Status.ActiveOperation.State {
	case forgev1alpha1.NodeOperationFailed:
		return r.quarantine(ctx, provision, node, "CleanupFailed", node.Status.ActiveOperation.Message)
	case forgev1alpha1.NodeOperationSucceeded:
		before := node.DeepCopy()
		node.Status.Assignment = nil
		node.Status.ActiveOperation = nil
		node.Status.Phase = forgev1alpha1.NodePhaseFree
		if err := r.Status().Patch(ctx, node, client.MergeFrom(before)); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(provision, bareMetalFinalizer)
		return ctrl.Result{}, r.Update(ctx, provision)
	default:
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
}

func (r *BareMetalHostProvisionReconciler) forceDetach(ctx context.Context, provision *infrav1.HostProvision) (ctrl.Result, error) {
	node, err := r.assignedNode(ctx, provision)
	if err != nil {
		return ctrl.Result{}, err
	}
	if node != nil {
		before := node.DeepCopy()
		node.Status.Phase = forgev1alpha1.NodePhaseQuarantined
		node.Status.Assignment = nil
		if node.Status.ActiveOperation != nil {
			node.Status.ActiveOperation.State = forgev1alpha1.NodeOperationFailed
			node.Status.ActiveOperation.Message = "force detached with unsafe-reuse acknowledgement"
		}
		apiMeta.SetStatusCondition(&node.Status.Conditions, metav1.Condition{Type: forgev1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "ForceDetached", Message: "host was force detached and must be repaired before reuse", ObservedGeneration: node.Generation})
		if err := r.Status().Patch(ctx, node, client.MergeFrom(before)); err != nil {
			return ctrl.Result{}, err
		}
	}
	if controllerutil.RemoveFinalizer(provision, bareMetalFinalizer) {
		return ctrl.Result{}, r.Update(ctx, provision)
	}
	return ctrl.Result{}, nil
}

func (r *BareMetalHostProvisionReconciler) quarantine(ctx context.Context, provision *infrav1.HostProvision, node *forgev1alpha1.GPUNode, reason, message string) (ctrl.Result, error) {
	before := node.DeepCopy()
	node.Status.Phase = forgev1alpha1.NodePhaseQuarantined
	if node.Status.ActiveOperation != nil {
		node.Status.ActiveOperation.State = forgev1alpha1.NodeOperationFailed
		node.Status.ActiveOperation.Message = truncateMessage(message)
		now := metav1.NewTime(r.Now().UTC())
		node.Status.ActiveOperation.LastUpdatedTime = &now
	}
	apiMeta.SetStatusCondition(&node.Status.Conditions, metav1.Condition{Type: forgev1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: reason, Message: truncateMessage(message), ObservedGeneration: node.Generation})
	if err := r.Status().Patch(ctx, node, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return r.failed(ctx, provision, reason, message)
}

func (r *BareMetalHostProvisionReconciler) pending(ctx context.Context, provision *infrav1.HostProvision, reason, message string) (ctrl.Result, error) {
	before := provision.DeepCopy()
	if provision.DeletionTimestamp.IsZero() {
		provision.Status.Phase = infrav1.HostProvisionPending
	} else {
		provision.Status.Phase = infrav1.HostProvisionDeleting
	}
	provision.Status.Message = truncateMessage(message)
	setHostCondition(provision, metav1.ConditionFalse, reason, message)
	if err := r.Status().Patch(ctx, provision, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
}

func (r *BareMetalHostProvisionReconciler) failed(ctx context.Context, provision *infrav1.HostProvision, reason, message string) (ctrl.Result, error) {
	before := provision.DeepCopy()
	provision.Status.Phase = infrav1.HostProvisionFailed
	provision.Status.Message = truncateMessage(message)
	setHostCondition(provision, metav1.ConditionFalse, reason, message)
	if err := r.Status().Patch(ctx, provision, client.MergeFrom(before)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

func (r *BareMetalHostProvisionReconciler) agentFresh(node *forgev1alpha1.GPUNode) bool {
	return node.Status.LastHeartbeatTime != nil && r.Now().Sub(node.Status.LastHeartbeatTime.Time) <= r.HeartbeatTimeout
}

func (r *BareMetalHostProvisionReconciler) operationTimedOut(node *forgev1alpha1.GPUNode) bool {
	return node.Status.ActiveOperation != nil && node.Status.ActiveOperation.StartedAt != nil && node.Status.ActiveOperation.State != forgev1alpha1.NodeOperationSucceeded && node.Status.ActiveOperation.State != forgev1alpha1.NodeOperationFailed && r.Now().Sub(node.Status.ActiveOperation.StartedAt.Time) > r.OperationTimeout
}

func (r *BareMetalHostProvisionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1.HostProvision{}).
		Watches(&forgev1alpha1.GPUNode{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
			var provisions infrav1.HostProvisionList
			if err := r.List(ctx, &provisions); err != nil {
				return nil
			}
			requests := make([]reconcile.Request, 0, len(provisions.Items))
			for i := range provisions.Items {
				requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&provisions.Items[i])})
			}
			return requests
		})).Complete(r)
}

func combinedSelector(hostClass, provision *metav1.LabelSelector) (labels.Selector, error) {
	selector := labels.NewSelector()
	for _, source := range []*metav1.LabelSelector{hostClass, provision} {
		if source == nil {
			continue
		}
		parsed, err := metav1.LabelSelectorAsSelector(source)
		if err != nil {
			return nil, err
		}
		requirements, selectable := parsed.Requirements()
		if !selectable {
			return nil, fmt.Errorf("selector is not selectable")
		}
		selector = selector.Add(requirements...)
	}
	return selector, nil
}

func meetsResources(node *forgev1alpha1.GPUNode, requested infrav1.MachineResources) bool {
	if requested.Architecture != "" && requested.Architecture != "native" && node.Status.CPU.Architecture != requested.Architecture {
		return false
	}
	if node.Status.CPU.Cores < requested.CPUs || node.Status.NVIDIAGPU.Count < requested.GPUCount {
		return false
	}
	if requested.GPUModel != "" && node.Status.NVIDIAGPU.Model != requested.GPUModel {
		return false
	}
	if !quantityAtLeast(node.Status.Memory, requested.Memory) {
		return false
	}
	var disk resource.Quantity
	for _, item := range node.Status.Disks {
		quantity, err := resource.ParseQuantity(item.Capacity)
		if err != nil {
			return false
		}
		disk.Add(quantity)
	}
	if requested.Disk == "" {
		return true
	}
	requiredDisk, err := resource.ParseQuantity(requested.Disk)
	return err == nil && disk.Cmp(requiredDisk) >= 0
}

func quantityAtLeast(actual, requested string) bool {
	if requested == "" {
		return true
	}
	actualQuantity, err := resource.ParseQuantity(actual)
	if err != nil {
		return false
	}
	requestedQuantity, err := resource.ParseQuantity(requested)
	return err == nil && actualQuantity.Cmp(requestedQuantity) >= 0
}

func assignmentMatches(assignment *forgev1alpha1.NodeAssignment, provision *infrav1.HostProvision) bool {
	return assignment != nil && assignment.Namespace == provision.Namespace && assignment.HostProvisionRef == provision.Name && (assignment.HostProvisionUID == "" || assignment.HostProvisionUID == string(provision.UID))
}

func nodeEnabledForAssignment(node *forgev1alpha1.GPUNode) bool {
	return node.Spec.Enabled == nil || *node.Spec.Enabled
}

func operationID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func nodeAddresses(node *forgev1alpha1.GPUNode) []infrav1.MachineAddress {
	addresses := make([]infrav1.MachineAddress, 0, len(node.Status.Addresses))
	for _, address := range node.Status.Addresses {
		addresses = append(addresses, infrav1.MachineAddress{Type: address.Type, Address: address.Address})
	}
	return addresses
}

func setHostCondition(provision *infrav1.HostProvision, status metav1.ConditionStatus, reason, message string) {
	apiMeta.SetStatusCondition(&provision.Status.Conditions, metav1.Condition{Type: "Ready", Status: status, Reason: reason, Message: truncateMessage(message), ObservedGeneration: provision.Generation})
}

func truncateMessage(message string) string {
	if len(message) <= 2048 {
		return message
	}
	return message[:2045] + "..."
}
