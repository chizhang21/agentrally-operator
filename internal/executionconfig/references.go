package executionconfig

import (
	"context"
	"fmt"

	"agentrally/operator/internal/allocation"
	"agentrally/operator/internal/diagnostics"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ObserveReferences validates every use against one read of each dependency.
// Only resource versions and optional absence leave this resolution.
func ObserveReferences(ctx context.Context, reader client.Reader, namespace string, template *corev1.PodTemplateSpec, modelKey *corev1.SecretKeySelector) ([]allocation.ConfigurationReference, error) {
	if ctx == nil || reader == nil || template == nil || namespace == "" {
		return nil, diagnostics.New("InvalidConfiguration", "native reference validation requires a namespace and Pod template; correct the deployment configuration", nil)
	}
	type observation struct {
		object client.Object
		err    error
	}
	seen := map[string]observation{}
	var versions []allocation.ConfigurationReference
	uses := PodReferences(template)
	if modelKey != nil {
		uses = append([]podReference{{Kind: "Secret", Name: modelKey.Name, Keys: []string{modelKey.Key}, modelCredential: true}}, uses...)
	}
	for _, ref := range uses {
		if ref.Name == "" {
			return nil, diagnostics.New("InvalidConfiguration", fmt.Sprintf("%s reference has no name in namespace %s; set its resource name", ref.Kind, namespace), nil)
		}
		key := ref.Kind + "/" + ref.Name
		entry, found := seen[key]
		if !found {
			entry.object = &corev1.ConfigMap{}
			if ref.Kind == "Secret" {
				entry.object = &corev1.Secret{}
			}
			entry.err = reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, entry.object)
			seen[key] = entry
			versions = append(versions, allocation.ConfigurationReference{Kind: ref.Kind, Name: ref.Name, ResourceVersion: entry.object.GetResourceVersion(), Missing: apierrors.IsNotFound(entry.err)})
		}
		if err := ref.validate(namespace, entry.object, entry.err); err != nil {
			return nil, err
		}
	}
	return versions, nil
}

// podReference preserves the requirements of each use of a Secret or ConfigMap.
// Optionality and keys belong to the use, not just to the referenced object.
type podReference struct {
	Kind, Name           string
	Keys                 []string
	Optional, BinaryData bool
	modelCredential      bool
}

func PodReferences(template *corev1.PodTemplateSpec) []podReference {
	var refs []podReference
	add := func(kind, name string, keys []string, optional, binaryData bool) {
		refs = append(refs, podReference{Kind: kind, Name: name, Keys: keys, Optional: optional, BinaryData: binaryData})
	}
	for _, containers := range [][]corev1.Container{template.Spec.InitContainers, template.Spec.Containers} {
		for _, container := range containers {
			for _, env := range container.Env {
				if env.ValueFrom == nil {
					continue
				}
				if ref := env.ValueFrom.SecretKeyRef; ref != nil {
					add("Secret", ref.Name, []string{ref.Key}, optionalReference(ref.Optional), false)
				}
				if ref := env.ValueFrom.ConfigMapKeyRef; ref != nil {
					add("ConfigMap", ref.Name, []string{ref.Key}, optionalReference(ref.Optional), false)
				}
			}
			for _, source := range container.EnvFrom {
				if ref := source.SecretRef; ref != nil {
					add("Secret", ref.Name, nil, optionalReference(ref.Optional), false)
				}
				if ref := source.ConfigMapRef; ref != nil {
					add("ConfigMap", ref.Name, nil, optionalReference(ref.Optional), false)
				}
			}
		}
	}
	for _, volume := range template.Spec.Volumes {
		if ref := volume.Secret; ref != nil {
			add("Secret", ref.SecretName, referenceKeys(ref.Items), optionalReference(ref.Optional), true)
		}
		if ref := volume.ConfigMap; ref != nil {
			add("ConfigMap", ref.Name, referenceKeys(ref.Items), optionalReference(ref.Optional), true)
		}
		if ref := volume.Projected; ref != nil {
			for _, source := range ref.Sources {
				if projection := source.Secret; projection != nil {
					add("Secret", projection.Name, referenceKeys(projection.Items), optionalReference(projection.Optional), true)
				}
				if projection := source.ConfigMap; projection != nil {
					add("ConfigMap", projection.Name, referenceKeys(projection.Items), optionalReference(projection.Optional), true)
				}
			}
		}
	}
	for _, ref := range template.Spec.ImagePullSecrets {
		add("Secret", ref.Name, nil, false, false)
	}
	return refs
}

func optionalReference(optional *bool) bool { return optional != nil && *optional }

func referenceKeys(items []corev1.KeyToPath) []string {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.Key)
	}
	return keys
}

func (ref podReference) validate(namespace string, object client.Object, readErr error) error {
	kind, name := ref.Kind, ref.Name
	for _, key := range ref.Keys {
		if key == "" {
			return diagnostics.New("InvalidConfiguration", fmt.Sprintf("%s %s/%s reference has no key; set the referenced key", kind, namespace, name), nil)
		}
	}
	if readErr != nil {
		if ref.modelCredential {
			return diagnostics.ReferenceError(kind, namespace, name, readErr)
		}
		if apierrors.IsNotFound(readErr) {
			if ref.Optional {
				return nil
			}
			return diagnostics.New("DependencyNotFound",
				fmt.Sprintf("%s %s/%s does not exist; create it in this namespace or correct the reference", kind, namespace, name),
				fmt.Errorf("read %s %s/%s: %w", kind, namespace, name, readErr))
		}
		reason := "DependencyReadFailed"
		action := "check API server connectivity and retry"
		if apierrors.IsForbidden(readErr) || apierrors.IsUnauthorized(readErr) {
			reason, action = "DependencyAccessDenied", "grant the operator permission to read this resource"
		}
		return diagnostics.New(reason, fmt.Sprintf("cannot read %s %s/%s; %s", kind, namespace, name, action), fmt.Errorf("read %s %s/%s: %w", kind, namespace, name, readErr))
	}
	if object.GetDeletionTimestamp() != nil {
		return diagnostics.New("DependencyTerminating", fmt.Sprintf("%s %s/%s is terminating; wait for deletion and recreate it or select another resource", kind, namespace, name), nil)
	}
	for _, key := range ref.Keys {
		present := false
		switch o := object.(type) {
		case *corev1.Secret:
			value, ok := o.Data[key]
			present = ok
			if ok && ref.modelCredential && len(value) == 0 {
				return diagnostics.New("InvalidConfiguration", fmt.Sprintf("model Secret %s/%s key %s must be nonempty", namespace, name, key), nil)
			}
		case *corev1.ConfigMap:
			_, present = o.Data[key]
			if !present && ref.BinaryData {
				_, present = o.BinaryData[key]
			}
		}
		if !present && !ref.Optional {
			return diagnostics.New("DependencyKeyMissing", fmt.Sprintf("%s %s/%s has no key %s; add the key or correct the reference", kind, namespace, name, key), nil)
		}
	}
	return nil
}
