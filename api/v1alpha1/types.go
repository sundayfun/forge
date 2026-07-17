package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

const (
	ConditionAccepted    = "Accepted"
	ConditionProgressing = "Progressing"
	ConditionReady       = "Ready"
	ConditionFailed      = "Failed"
)

// +kubebuilder:validation:Enum=Pending;Progressing;Ready;Succeeded;Failed;Deleting
type Phase string

const (
	PhasePending     Phase = "Pending"
	PhaseProgressing Phase = "Progressing"
	PhaseReady       Phase = "Ready"
	PhaseSucceeded   Phase = "Succeeded"
	PhaseFailed      Phase = "Failed"
	PhaseDeleting    Phase = "Deleting"
)

// +kubebuilder:validation:Enum=Training;Inference
type ClusterPurpose string

const (
	PurposeTraining  ClusterPurpose = "Training"
	PurposeInference ClusterPurpose = "Inference"
)

// +kubebuilder:validation:Enum=Free;Reserved;Resetting;Joining;Ready;Draining;Quarantined
type NodePhase string

const (
	NodePhaseFree        NodePhase = "Free"
	NodePhaseReserved    NodePhase = "Reserved"
	NodePhaseResetting   NodePhase = "Resetting"
	NodePhaseJoining     NodePhase = "Joining"
	NodePhaseReady       NodePhase = "Ready"
	NodePhaseDraining    NodePhase = "Draining"
	NodePhaseQuarantined NodePhase = "Quarantined"
)

// +kubebuilder:validation:Enum=KServe;LLMD
type InferenceEngine string

const (
	EngineKServe InferenceEngine = "KServe"
	EngineLLMD   InferenceEngine = "LLMD"
)

type TenantSpec struct {
	Namespace string `json:"namespace,omitempty"`
	// +kubebuilder:validation:Minimum=0
	TrainingGPUQuota int32 `json:"trainingGPUQuota,omitempty"`
	// +kubebuilder:validation:Minimum=0
	InferenceGPUQuota int32 `json:"inferenceGPUQuota,omitempty"`
}

type TenantStatus struct {
	Namespace          string             `json:"namespace,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=ftenant
// +kubebuilder:subresource:status
type Tenant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              TenantSpec   `json:"spec,omitempty"`
	Status            TenantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Tenant `json:"items"`
}

type GPUNodeSpec struct {
	Address  string `json:"address,omitempty"`
	GPUModel string `json:"gpuModel"`
	// +kubebuilder:validation:Minimum=1
	GPUCount  int32  `json:"gpuCount"`
	Site      string `json:"site,omitempty"`
	Simulated bool   `json:"simulated,omitempty"`
}

type NodeAssignment struct {
	Namespace   string         `json:"namespace"`
	ClusterName string         `json:"clusterName"`
	Purpose     ClusterPurpose `json:"purpose"`
}

type GPUNodeStatus struct {
	Phase              NodePhase          `json:"phase,omitempty"`
	AvailableGPUs      int32              `json:"availableGPUs,omitempty"`
	Assignment         *NodeAssignment    `json:"assignment,omitempty"`
	LastHeartbeatTime  *metav1.Time       `json:"lastHeartbeatTime,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=gpunode
// +kubebuilder:subresource:status
type GPUNode struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              GPUNodeSpec   `json:"spec,omitempty"`
	Status            GPUNodeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type GPUNodeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []GPUNode `json:"items"`
}

type ClusterNetworkSpec struct {
	// +kubebuilder:default="10.244.0.0/16"
	PodCIDR string `json:"podCIDR,omitempty"`
	// +kubebuilder:default="10.96.0.0/12"
	ServiceCIDR string `json:"serviceCIDR,omitempty"`
}

// +kubebuilder:validation:Enum=Flannel
type CNIProvider string

const CNIFlannel CNIProvider = "Flannel"

// +kubebuilder:validation:Enum=LocalSim
type RuntimeAddonProfile string

const RuntimeAddonLocalSim RuntimeAddonProfile = "LocalSim"

type ClusterAddonSpec struct {
	// +kubebuilder:default=Flannel
	CNI CNIProvider `json:"cni,omitempty"`
	// +kubebuilder:default=LocalSim
	RuntimeProfile RuntimeAddonProfile `json:"runtimeProfile,omitempty"`
}

type WorkloadClusterSpec struct {
	TenantRef string         `json:"tenantRef"`
	Purpose   ClusterPurpose `json:"purpose"`
	// +kubebuilder:default="v1.36.1"
	// +kubebuilder:validation:Pattern=`^v[0-9]+\.[0-9]+\.[0-9]+$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="kubernetesVersion is immutable"
	KubernetesVersion string             `json:"kubernetesVersion,omitempty"`
	Network           ClusterNetworkSpec `json:"network,omitempty"`
	Addons            ClusterAddonSpec   `json:"addons,omitempty"`
}

type WorkloadClusterStatus struct {
	Phase               Phase              `json:"phase,omitempty"`
	Provider            string             `json:"provider,omitempty"`
	CCPEndpoint         string             `json:"ccpEndpoint,omitempty"`
	CAPIClusterRef      string             `json:"capiClusterRef,omitempty"`
	KubeconfigSecretRef string             `json:"kubeconfigSecretRef,omitempty"`
	ReadyNodes          int32              `json:"readyNodes,omitempty"`
	ObservedGeneration  int64              `json:"observedGeneration,omitempty"`
	Conditions          []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=wcluster
// +kubebuilder:subresource:status
type WorkloadCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              WorkloadClusterSpec   `json:"spec,omitempty"`
	Status            WorkloadClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type WorkloadClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadCluster `json:"items"`
}

type NodePoolResourceSpec struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=2
	CPUs int32 `json:"cpus,omitempty"`
	// +kubebuilder:default="4Gi"
	Memory string `json:"memory,omitempty"`
	// +kubebuilder:default="20Gi"
	Disk string `json:"disk,omitempty"`
	// +kubebuilder:validation:Enum=amd64;arm64;native
	// +kubebuilder:default=native
	Architecture string `json:"architecture,omitempty"`
}

type NodePoolGPUSpec struct {
	Model string `json:"model,omitempty"`
	// +kubebuilder:validation:Minimum=0
	Count     int32 `json:"count,omitempty"`
	Simulated bool  `json:"simulated,omitempty"`
}

type NodePoolSpec struct {
	// +kubebuilder:validation:MinLength=1
	ClusterRef string `json:"clusterRef"`
	// +kubebuilder:validation:Minimum=0
	Replicas  int32                `json:"replicas,omitempty"`
	Resources NodePoolResourceSpec `json:"resources,omitempty"`
	GPU       NodePoolGPUSpec      `json:"gpu,omitempty"`
}

type NodePoolNodeStatus struct {
	Name             string   `json:"name,omitempty"`
	ProviderID       string   `json:"providerID,omitempty"`
	HostProvisionRef string   `json:"hostProvisionRef,omitempty"`
	Addresses        []string `json:"addresses,omitempty"`
}

type NodePoolStatus struct {
	Phase                Phase                `json:"phase,omitempty"`
	Replicas             int32                `json:"replicas,omitempty"`
	ReadyReplicas        int32                `json:"readyReplicas,omitempty"`
	MachineDeploymentRef string               `json:"machineDeploymentRef,omitempty"`
	Nodes                []NodePoolNodeStatus `json:"nodes,omitempty"`
	ObservedGeneration   int64                `json:"observedGeneration,omitempty"`
	Conditions           []metav1.Condition   `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=np
// +kubebuilder:subresource:status
type NodePool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              NodePoolSpec   `json:"spec,omitempty"`
	Status            NodePoolStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type NodePoolList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NodePool `json:"items"`
}

type TrainingRunSpec struct {
	// +kubebuilder:validation:MinLength=1
	ClusterRef string   `json:"clusterRef"`
	RuntimeRef string   `json:"runtimeRef,omitempty"`
	Image      string   `json:"image"`
	Command    []string `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	// +kubebuilder:validation:Minimum=1
	Nodes int32 `json:"nodes,omitempty"`
	// +kubebuilder:validation:Minimum=1
	GPUsPerNode int32             `json:"gpusPerNode,omitempty"`
	InputURIs   []string          `json:"inputURIs,omitempty"`
	OutputURI   string            `json:"outputURI"`
	Deadline    *metav1.Duration  `json:"deadline,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
}

type TrainingRunStatus struct {
	Phase              Phase              `json:"phase,omitempty"`
	BackendRef         string             `json:"backendRef,omitempty"`
	ArtifactURI        string             `json:"artifactURI,omitempty"`
	StartTime          *metav1.Time       `json:"startTime,omitempty"`
	CompletionTime     *metav1.Time       `json:"completionTime,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=train
// +kubebuilder:subresource:status
type TrainingRun struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              TrainingRunSpec   `json:"spec,omitempty"`
	Status            TrainingRunStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type TrainingRunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []TrainingRun `json:"items"`
}

type InferenceProfileSpec struct {
	Engine  InferenceEngine `json:"engine"`
	Runtime string          `json:"runtime"`
	Image   string          `json:"image"`
	// +kubebuilder:validation:Minimum=1
	GPUsPerReplica int32 `json:"gpusPerReplica,omitempty"`
	// +kubebuilder:validation:Minimum=1
	TensorParallelism int32 `json:"tensorParallelism,omitempty"`
	LocalSimulation   bool  `json:"localSimulation,omitempty"`
}

type InferenceProfileStatus struct {
	Phase              Phase              `json:"phase,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=iprofile
// +kubebuilder:subresource:status
type InferenceProfile struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              InferenceProfileSpec   `json:"spec,omitempty"`
	Status            InferenceProfileStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type InferenceProfileList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InferenceProfile `json:"items"`
}

type ModelDeploymentSpec struct {
	// +kubebuilder:validation:MinLength=1
	ClusterRef string `json:"clusterRef"`
	ProfileRef string `json:"profileRef"`
	ModelURI   string `json:"modelURI"`
	// +kubebuilder:validation:Minimum=1
	Replicas int32 `json:"replicas,omitempty"`
}

type ModelDeploymentStatus struct {
	Phase              Phase              `json:"phase,omitempty"`
	BackendRef         string             `json:"backendRef,omitempty"`
	URL                string             `json:"url,omitempty"`
	ReadyReplicas      int32              `json:"readyReplicas,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=model
// +kubebuilder:subresource:status
type ModelDeployment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ModelDeploymentSpec   `json:"spec,omitempty"`
	Status            ModelDeploymentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ModelDeploymentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ModelDeployment `json:"items"`
}
