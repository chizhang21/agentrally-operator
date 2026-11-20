package executionconfig

import (
	"context"
	"fmt"
	"strings"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/capabilities"
	"agentrally/operator/internal/controller"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Validation describes configuration evidence, never execution or enforcement.
type capabilityValidation struct {
	condition metav1.Condition
	messages  []string
}

func newCapabilityValidation(generation int64) capabilityValidation {
	return capabilityValidation{condition: metav1.Condition{
		Type: controller.ConditionCapabilityValidated, Status: metav1.ConditionTrue, ObservedGeneration: generation,
		Reason:  "ConfigurationObserved",
		Message: "Native references and available capability evidence checked; execution is not verified",
	}}
}

func (v *capabilityValidation) add(status metav1.ConditionStatus, reason, message string) {
	if status == metav1.ConditionTrue {
		return
	}
	if v.condition.Status == metav1.ConditionTrue || (status == metav1.ConditionFalse && v.condition.Status != metav1.ConditionFalse) {
		v.condition.Status, v.condition.Reason = status, reason
	}
	v.messages = append(v.messages, message)
	v.condition.Message = strings.Join(v.messages, "; ")
}

func ValidateCapabilities(ctx context.Context, reader client.Reader, namespace string, generation int64, group *v1.AgentGroup, pod *corev1.PodSpec) metav1.Condition {
	v := newCapabilityValidation(generation)
	validateExecutionPolicy(pod, group.Spec.ExecutionPolicy, &v)
	if pod.RuntimeClassName != nil {
		validateRuntime(ctx, reader, pod, &v)
	}
	validateStorage(ctx, reader, namespace, pod, &v)
	if group.Spec.NetworkPolicy != nil {
		c := capabilities.NetworkCondition(capabilities.ReadReport(ctx, reader), generation)
		v.add(c.Status, c.Reason, c.Message)
	}
	return v.condition
}

func validateRuntime(ctx context.Context, reader client.Reader, pod *corev1.PodSpec, v *capabilityValidation) {
	rc := &nodev1.RuntimeClass{}
	if err := reader.Get(ctx, client.ObjectKey{Name: *pod.RuntimeClassName}, rc); err != nil {
		if apierrors.IsNotFound(err) {
			v.add(metav1.ConditionFalse, "RuntimeClassNotFound", fmt.Sprintf("RuntimeClass %q does not exist", *pod.RuntimeClassName))
		} else {
			v.add(metav1.ConditionUnknown, "RuntimeReadFailed", "RuntimeClass could not be read")
		}
		return
	}
	if rc.DeletionTimestamp != nil {
		v.add(metav1.ConditionFalse, "RuntimeClassTerminating", "Selected RuntimeClass is terminating")
		return
	}
	if rc.Scheduling == nil {
		return
	}
	for key, value := range rc.Scheduling.NodeSelector {
		if supplied, ok := pod.NodeSelector[key]; ok && supplied != value {
			v.add(metav1.ConditionFalse, "RuntimeSchedulingConflict", fmt.Sprintf("RuntimeClass requires %s=%s but Pod nodeSelector requires %s", key, value, supplied))
			return
		}
	}
}

func validateStorage(ctx context.Context, reader client.Reader, namespace string, pod *corev1.PodSpec, v *capabilityValidation) {
	containers := append(append([]corev1.Container{}, pod.Containers...), pod.InitContainers...)
	for _, volume := range pod.Volumes {
		if volume.PersistentVolumeClaim == nil {
			continue
		}
		pvc := &corev1.PersistentVolumeClaim{}
		name := volume.PersistentVolumeClaim.ClaimName
		if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, pvc); err != nil {
			if apierrors.IsNotFound(err) {
				v.add(metav1.ConditionFalse, "PVCNotFound", fmt.Sprintf("PVC %q does not exist", name))
			} else {
				v.add(metav1.ConditionUnknown, "PVCReadFailed", fmt.Sprintf("PVC %q could not be read", name))
			}
			continue
		}
		if pvc.DeletionTimestamp != nil || pvc.Status.Phase == corev1.ClaimLost {
			v.add(metav1.ConditionFalse, "PVCUnavailable", fmt.Sprintf("PVC %q is terminating or lost", name))
			continue
		}
		block := pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock
		for _, container := range containers {
			for _, mount := range container.VolumeMounts {
				if mount.Name == volume.Name && block {
					v.add(metav1.ConditionFalse, "VolumeModeMismatch", fmt.Sprintf("PVC %q is raw Block and cannot be mounted as a directory", name))
				}
			}
			for _, device := range container.VolumeDevices {
				if device.Name == volume.Name && !block {
					v.add(metav1.ConditionFalse, "VolumeModeMismatch", fmt.Sprintf("PVC %q is Filesystem and cannot be exposed as a block device", name))
				}
			}
		}
		// Pending/WaitForFirstConsumer is allowed: Core must create the Pod first.
	}
}
