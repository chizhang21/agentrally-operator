package clustercheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	v1 "agentrally/operator/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const mountPath = "/volume"

// RunProbe is the tokenless workload entry point in the Operator image.
func RunProbe(args []string) error {
	if len(args) == 1 && args[0] == "runtime" {
		return nil
	}
	if len(args) != 2 || args[1] == "" || filepath.Base(args[1]) != args[1] {
		return errors.New("expected a storage operation and check UID")
	}
	marker := filepath.Join(mountPath, "agentrally-check-"+args[1])
	switch args[0] {
	case "write":
		f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err == nil {
			_, err = f.WriteString(args[1])
			return errors.Join(err, f.Close())
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		// The writer can be recreated after completing but before status is recorded.
	case "read":
	default:
		return fmt.Errorf("unknown probe operation %q", args[0])
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return err
	}
	if string(data) != args[1] {
		return errors.New("workspace marker does not match this check")
	}
	return nil
}

func metadata(check *v1.ClusterCheck, suffix string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: "check-" + string(check.UID) + "-" + suffix, Namespace: check.Namespace,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: v1.GroupVersion.String(), Kind: "ClusterCheck", Name: check.Name, UID: check.UID, Controller: ptr.To(true)}},
	}
}

func claim(check *v1.ClusterCheck) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metadata(check, "volume"), Spec: corev1.PersistentVolumeClaimSpec{
		StorageClassName: &check.Spec.StorageClassName, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		VolumeMode: ptr.To(corev1.PersistentVolumeFilesystem),
		Resources:  corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
	}}
}

func probePod(check *v1.ClusterCheck, image, operation string) *corev1.Pod {
	container := corev1.Container{
		Name: "probe", Image: image, TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError, Args: []string{"--cluster-check", operation},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true),
			Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("96Mi")},
		},
	}
	spec := corev1.PodSpec{
		NodeSelector:                 map[string]string{corev1.LabelOSStable: "linux"},
		AutomountServiceAccountToken: ptr.To(false), EnableServiceLinks: ptr.To(false),
		RestartPolicy: corev1.RestartPolicyNever, ActiveDeadlineSeconds: ptr.To(int64(300)),
		SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: ptr.To(true), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
	}
	if check.Spec.RuntimeClassName != "" {
		spec.RuntimeClassName = &check.Spec.RuntimeClassName
	}
	if operation != "runtime" {
		readOnly := operation == "read"
		container.Args = append(container.Args, string(check.UID))
		container.VolumeMounts = []corev1.VolumeMount{{Name: "volume", MountPath: mountPath, ReadOnly: readOnly}}
		spec.Volumes = []corev1.Volume{{Name: "volume", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: metadata(check, "volume").Name, ReadOnly: readOnly}}}}
	}
	spec.Containers = []corev1.Container{container}
	return &corev1.Pod{ObjectMeta: metadata(check, operation), Spec: spec}
}
