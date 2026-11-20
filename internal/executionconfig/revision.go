package executionconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"agentrally/operator/internal/allocation"
	"agentrally/operator/internal/diagnostics"
	"agentrally/operator/internal/podconfig"

	corev1 "k8s.io/api/core/v1"
)

// Revision records creation inputs without hashing credential contents.
// Resource versions deliberately make rotation visible even for unchanged references.
func Revision(config allocation.Configuration) (string, error) {
	template, agentContainer, claims := config.PodTemplate, config.AgentContainer, config.VolumeClaimTemplates
	if template == nil {
		return "", diagnostics.New("InvalidConfiguration", "configuration revision requires a Pod template", nil)
	}
	desired := template.DeepCopy()
	podconfig.StripMarkers(&desired.Spec)
	index := podconfig.AgentIndex(desired.Spec.Containers, agentContainer)
	if index < 0 {
		return "", diagnostics.New("InvalidConfiguration", "the selected Agent container does not exist", nil)
	}
	// The default and an explicit first-container selection share identity. Keep
	// their existing fingerprints; other selections stamp a different container.
	selected := ""
	if index > 0 {
		selected = desired.Spec.Containers[index].Name
	}
	refs := make([]allocation.ConfigurationReference, 0, len(config.References)+2)
	refs = append(refs, config.References...)
	if config.Workspace != nil {
		refs = append(refs, allocation.ConfigurationReference{Kind: "PersistentVolumeClaim", Name: config.Workspace.ClaimName, UID: string(config.Workspace.UID)})
	}
	if config.Definition != nil {
		refs = append(refs, allocation.ConfigurationReference{Kind: "AgentDefinition", Name: config.Definition.Name, UID: string(config.Definition.UID), ResourceVersion: config.Definition.Revision})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Kind+"/"+refs[i].Name < refs[j].Kind+"/"+refs[j].Name })
	encoded, err := json.Marshal(struct {
		Template             *corev1.PodTemplateSpec                `json:"template"`
		References           []allocation.ConfigurationReference    `json:"references"`
		AgentContainer       string                                 `json:"agentContainer,omitempty"`
		VolumeClaimTemplates []corev1.PersistentVolumeClaimTemplate `json:"volumeClaimTemplates,omitempty"`
	}{desired, refs, selected, claims})
	if err != nil {
		return "", diagnostics.New("InvalidConfiguration", "cannot encode the Pod configuration", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func ValidateMarker(template *corev1.PodTemplateSpec) error {
	if template == nil {
		return diagnostics.New("InvalidConfiguration", "a Pod template is required", nil)
	}
	for _, containers := range [][]corev1.Container{template.Spec.Containers, template.Spec.InitContainers} {
		for _, container := range containers {
			for _, env := range container.Env {
				if env.Name == podconfig.RevisionEnv {
					return diagnostics.New("InvalidConfiguration", "AGENTRALLY_CONFIGURATION_REVISION is reserved for operator configuration observation; remove it from the Pod template", nil)
				}
			}
		}
	}
	return nil
}
