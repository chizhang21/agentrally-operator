package allocation

import (
	v1 "agentrally/operator/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
)

// Configuration is the resolved creation input shared by revision calculation,
// immutable pool snapshots and assignment validation. Callers copy it before
// stamping or projecting native Pod fields.
type Configuration struct {
	References           []ConfigurationReference
	PodTemplate          *corev1.PodTemplateSpec
	VolumeClaimTemplates []corev1.PersistentVolumeClaimTemplate
	Service              bool
	AgentContainer       string
	Workspace            *v1.WorkspaceBinding
	Definition           *v1.DefinitionBinding
}

// ConfigurationReference records dependency identity for fingerprinting without retaining its data.
type ConfigurationReference struct {
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	ResourceVersion string `json:"resourceVersion,omitempty"`
	UID             string `json:"uid,omitempty"`
	Missing         bool   `json:"missing,omitempty"`
}
