package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// ClusterCheckSpec selects a one-shot check in this namespace.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="create a new ClusterCheck to change the probe"
// +kubebuilder:validation:XValidation:rule="self.type != 'Runtime' || (has(self.runtimeClassName) && !has(self.storageClassName))",message="Runtime requires only a runtimeClassName"
// +kubebuilder:validation:XValidation:rule="self.type != 'Storage' || has(self.storageClassName)",message="Storage requires a storageClassName"
type ClusterCheckSpec struct {
	// +kubebuilder:validation:Enum=Runtime;Storage
	Type string `json:"type"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	StorageClassName string `json:"storageClassName,omitempty"`
}

type ClusterCheckStatus struct {
	// Running starts the probe. Verifying remounts a written claim in a new Pod.
	Phase   string `json:"phase,omitempty"`
	Message string `json:"message,omitempty"`
	// NodeName is the node on which the most recently observed probe Pod was scheduled.
	NodeName string `json:"nodeName,omitempty"`
	// ClaimUID identifies the temporary claim used by both storage Pods.
	ClaimUID    types.UID    `json:"claimUID,omitempty"`
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=".status.nodeName"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type ClusterCheck struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ClusterCheckSpec   `json:"spec"`
	Status            ClusterCheckStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type ClusterCheckList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterCheck `json:"items"`
}
