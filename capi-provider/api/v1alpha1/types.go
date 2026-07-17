package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type APIEndpoint struct {
	Host string `json:"host,omitempty"`
	Port int32  `json:"port,omitempty"`
}

type ProvisionedStatus struct {
	Provisioned *bool `json:"provisioned,omitempty"`
}

type ForgeClusterSpec struct {
	ControlPlaneEndpoint        APIEndpoint `json:"controlPlaneEndpoint,omitempty"`
	ExternalManagedControlPlane bool        `json:"externalManagedControlPlane,omitempty"`
}

type ForgeClusterStatus struct {
	Ready          bool               `json:"ready,omitempty"`
	Initialization ProvisionedStatus  `json:"initialization,omitempty"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,categories=cluster-api
// +kubebuilder:subresource:status
type ForgeCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ForgeClusterSpec   `json:"spec,omitempty"`
	Status            ForgeClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ForgeClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ForgeCluster `json:"items"`
}

type MachineResources struct {
	// +kubebuilder:validation:Minimum=1
	CPUs   int32  `json:"cpus"`
	Memory string `json:"memory"`
	Disk   string `json:"disk"`
	// +kubebuilder:validation:Enum=amd64;arm64;native
	Architecture string `json:"architecture,omitempty"`
	GPUModel     string `json:"gpuModel,omitempty"`
	// +kubebuilder:validation:Minimum=0
	GPUCount     int32 `json:"gpuCount,omitempty"`
	SimulatedGPU bool  `json:"simulatedGPU,omitempty"`
}

type ForgeMachineSpec struct {
	Resources  MachineResources `json:"resources"`
	ProviderID *string          `json:"providerID,omitempty"`
}

type MachineAddress struct {
	Type    string `json:"type"`
	Address string `json:"address"`
}

type ForgeMachineStatus struct {
	Ready          bool               `json:"ready,omitempty"`
	ProviderID     string             `json:"providerID,omitempty"`
	Addresses      []MachineAddress   `json:"addresses,omitempty"`
	Initialization ProvisionedStatus  `json:"initialization,omitempty"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,categories=cluster-api
// +kubebuilder:subresource:status
type ForgeMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ForgeMachineSpec   `json:"spec,omitempty"`
	Status            ForgeMachineStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ForgeMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ForgeMachine `json:"items"`
}

type ForgeMachineTemplateResource struct {
	Spec ForgeMachineSpec `json:"spec"`
}

type ForgeMachineTemplateSpec struct {
	Template ForgeMachineTemplateResource `json:"template"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,categories=cluster-api
type ForgeMachineTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ForgeMachineTemplateSpec `json:"spec,omitempty"`
}

// +kubebuilder:object:root=true
type ForgeMachineTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ForgeMachineTemplate `json:"items"`
}

// +kubebuilder:validation:Enum=Pending;Provisioning;Running;Failed;Deleting
type HostProvisionPhase string

const (
	HostProvisionPending      HostProvisionPhase = "Pending"
	HostProvisionProvisioning HostProvisionPhase = "Provisioning"
	HostProvisionRunning      HostProvisionPhase = "Running"
	HostProvisionFailed       HostProvisionPhase = "Failed"
	HostProvisionDeleting     HostProvisionPhase = "Deleting"
)

type HostProvisionSpec struct {
	ClusterName         string                      `json:"clusterName"`
	MachineName         string                      `json:"machineName"`
	Resources           MachineResources            `json:"resources"`
	BootstrapSecretRef  corev1.LocalObjectReference `json:"bootstrapSecretRef"`
	AgentTokenSecretRef corev1.LocalObjectReference `json:"agentTokenSecretRef"`
}

type HostProvisionStatus struct {
	Phase             HostProvisionPhase `json:"phase,omitempty"`
	ProviderID        string             `json:"providerID,omitempty"`
	Addresses         []MachineAddress   `json:"addresses,omitempty"`
	LastHeartbeatTime *metav1.Time       `json:"lastHeartbeatTime,omitempty"`
	Message           string             `json:"message,omitempty"`
	Conditions        []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=hostprov
// +kubebuilder:subresource:status
type HostProvision struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              HostProvisionSpec   `json:"spec,omitempty"`
	Status            HostProvisionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type HostProvisionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HostProvision `json:"items"`
}

type EndpointPort struct {
	Name       string `json:"name"`
	ListenPort int32  `json:"listenPort"`
	TargetPort int32  `json:"targetPort"`
}

type HostEndpointSpec struct {
	AdvertiseAddress string                      `json:"advertiseAddress"`
	ServiceRef       corev1.LocalObjectReference `json:"serviceRef"`
	Ports            []EndpointPort              `json:"ports"`
}

type HostEndpointStatus struct {
	Ready      bool               `json:"ready,omitempty"`
	Message    string             `json:"message,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=hostep
// +kubebuilder:subresource:status
type HostEndpoint struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              HostEndpointSpec   `json:"spec,omitempty"`
	Status            HostEndpointStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type HostEndpointList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HostEndpoint `json:"items"`
}
