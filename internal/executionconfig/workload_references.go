package executionconfig

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Only an authoritative, named NotFound proves the workload reference is missing.
// Transport failures (including synthesized proxy 404s) must not veto allocation.
func (v *capabilityValidation) referenceFailure(kind, name string, err error) {
	var status apierrors.APIStatus
	if apierrors.IsNotFound(err) && !apierrors.IsUnexpectedServerError(err) && errors.As(err, &status) {
		if details := status.Status().Details; details != nil && name != "" && details.Name == name {
			v.add(metav1.ConditionFalse, kind+"NotFound", fmt.Sprintf("%s %q does not exist", kind, name))
			return
		}
	}
	v.add(metav1.ConditionUnknown, "ReferenceReadFailed", fmt.Sprintf("Could not verify %s %q", kind, name))
}

func (v *capabilityValidation) checkRuntimeClass(ctx context.Context, reader client.Reader, pod *corev1.PodSpec) {
	if pod.RuntimeClassName == nil {
		return
	}
	name := *pod.RuntimeClassName
	var class nodev1.RuntimeClass
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, &class); err != nil {
		v.referenceFailure("RuntimeClass", name, err)
		return
	}
	if class.DeletionTimestamp != nil {
		v.add(metav1.ConditionFalse, "RuntimeClassTerminating", fmt.Sprintf("RuntimeClass %q is terminating", name))
	}
	if class.Scheduling == nil {
		return
	}
	// Keep the public condition stable when multiple selectors conflict.
	for _, key := range slices.Sorted(maps.Keys(class.Scheduling.NodeSelector)) {
		if value, set := pod.NodeSelector[key]; set && value != class.Scheduling.NodeSelector[key] {
			v.add(metav1.ConditionFalse, "RuntimeSchedulingConflict", fmt.Sprintf("Pod nodeSelector %q conflicts with RuntimeClass %q", key, name))
		}
	}
}

func (v *capabilityValidation) claimMode(ctx context.Context, reader client.Reader, namespace, name string) corev1.PersistentVolumeMode {
	if namespace == "" {
		v.add(metav1.ConditionUnknown, "ReferenceReadFailed", "Cannot verify PVC without a workload namespace")
		return ""
	}
	var pvc corev1.PersistentVolumeClaim
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &pvc); err != nil {
		v.referenceFailure("PVC", name, err)
		return ""
	}
	if pvc.DeletionTimestamp != nil || pvc.Status.Phase == corev1.ClaimLost {
		v.add(metav1.ConditionFalse, "PVCUnavailable", fmt.Sprintf("PVC %q is terminating or lost", name))
		return ""
	}
	// Pending is valid: binding can wait for the first consumer.
	return ptr.Deref(pvc.Spec.VolumeMode, corev1.PersistentVolumeFilesystem)
}

func (v *capabilityValidation) checkVolumeClaims(ctx context.Context, reader client.Reader, namespace string, pod *corev1.PodSpec) {
	claimModes := map[string]corev1.PersistentVolumeMode{}
	volumeModes := map[string]corev1.PersistentVolumeMode{}
	for _, volume := range pod.Volumes {
		if volume.PersistentVolumeClaim == nil {
			continue
		}
		name := volume.PersistentVolumeClaim.ClaimName
		mode, seen := claimModes[name]
		if !seen {
			mode = v.claimMode(ctx, reader, namespace, name)
			claimModes[name] = mode
		}
		volumeModes[volume.Name] = mode
	}
	if len(volumeModes) == 0 {
		return
	}
	check := func(container string, mounts []corev1.VolumeMount, devices []corev1.VolumeDevice) {
		for _, mount := range mounts {
			if volumeModes[mount.Name] == corev1.PersistentVolumeBlock {
				v.add(metav1.ConditionFalse, "VolumeModeMismatch", fmt.Sprintf("Container %q mounts block volume %q as a directory", container, mount.Name))
			}
		}
		for _, device := range devices {
			if volumeModes[device.Name] == corev1.PersistentVolumeFilesystem {
				v.add(metav1.ConditionFalse, "VolumeModeMismatch", fmt.Sprintf("Container %q uses filesystem volume %q as a block device", container, device.Name))
			}
		}
	}
	for _, c := range pod.InitContainers {
		check(c.Name, c.VolumeMounts, c.VolumeDevices)
	}
	for _, c := range pod.Containers {
		check(c.Name, c.VolumeMounts, c.VolumeDevices)
	}
	for _, c := range pod.EphemeralContainers {
		check(c.Name, c.VolumeMounts, c.VolumeDevices)
	}
}
