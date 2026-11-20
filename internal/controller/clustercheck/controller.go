// Package clustercheck runs one-shot probes independently of passive discovery.
package clustercheck

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	v1 "agentrally/operator/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	running   = "Running"
	verifying = "Verifying"
	succeeded = "Succeeded"
	failed    = "Failed"
	deadline  = 5 * time.Minute
	poll      = 2 * time.Second
)

var errOwnership = errors.New("probe resource has a different owner")
var errClaimChanged = errors.New("the original probe PVC disappeared or was replaced")

type reconciler struct {
	client.Client
	reader client.Reader
	image  string
}

func SetupWithManager(mgr ctrl.Manager, image string) error {
	return ctrl.NewControllerManagedBy(mgr).For(&v1.ClusterCheck{}).Complete(&reconciler{mgr.GetClient(), mgr.GetAPIReader(), image})
}

func (r *reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	check := &v1.ClusterCheck{}
	if err := r.Get(ctx, req.NamespacedName, check); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !check.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil // Owner references also clean up a cancelled check.
	}
	if check.Status.CompletedAt != nil {
		return r.cleanup(ctx, check)
	}
	before := check.Status
	if time.Since(check.CreationTimestamp.Time) >= deadline {
		check.Status.Phase = failed
		check.Status.Message = "Check deadline exceeded. " + check.Status.Message
	} else if err := r.advance(ctx, check); err != nil {
		if !(apierrors.IsForbidden(err) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) || apierrors.IsNotFound(err) || errors.Is(err, errOwnership) || errors.Is(err, errClaimChanged)) {
			return ctrl.Result{}, err
		}
		check.Status.Phase, check.Status.Message = failed, err.Error()
	}
	if check.Status.Phase == failed || check.Status.Phase == succeeded {
		now := metav1.Now()
		check.Status.CompletedAt = &now
	}
	if check.Status != before {
		if err := r.Status().Update(ctx, check); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: poll}, nil
}

func (r *reconciler) advance(ctx context.Context, check *v1.ClusterCheck) error {
	if check.Status.Phase == "" {
		if r.image == "" {
			check.Status.Phase, check.Status.Message = failed, "Set CLUSTER_CHECK_IMAGE on the Operator"
			return nil
		}
		if name := check.Spec.RuntimeClassName; name != "" {
			if err := r.reader.Get(ctx, client.ObjectKey{Name: name}, &nodev1.RuntimeClass{}); err != nil {
				return err
			}
		}
		if check.Spec.Type == "Storage" {
			if err := r.reader.Get(ctx, client.ObjectKey{Name: check.Spec.StorageClassName}, &storagev1.StorageClass{}); err != nil {
				return err
			}
		}
		check.Status.Phase, check.Status.Message = running, "Starting probe"
		return nil
	}
	operation := "runtime"
	if check.Spec.Type == "Storage" {
		pvc := &corev1.PersistentVolumeClaim{}
		// Never recreate a lost volume after recording its identity.
		if err := r.ensure(ctx, check, claim(check), pvc, check.Status.ClaimUID == ""); err != nil {
			return err
		}
		if !pvc.DeletionTimestamp.IsZero() || (check.Status.ClaimUID != "" && pvc.UID != check.Status.ClaimUID) {
			return errClaimChanged
		}
		if ptr.Deref(pvc.Spec.StorageClassName, "") != check.Spec.StorageClassName {
			check.Status.Phase, check.Status.Message = failed, "The admitted PVC uses a different StorageClass"
			return nil
		}
		if check.Status.ClaimUID == "" {
			check.Status.ClaimUID = pvc.UID
			return nil
		}
		operation = "write"
		if check.Status.Phase == verifying {
			gone, err := r.remove(ctx, check, &corev1.Pod{ObjectMeta: metadata(check, "write")})
			if err != nil || !gone {
				return err
			}
			operation = "read"
		}
	}
	desired := probePod(check, r.image, operation)
	pod := &corev1.Pod{}
	if err := r.ensure(ctx, check, desired, pod, true); err != nil {
		return err
	}
	if pod.Spec.NodeName != "" {
		check.Status.NodeName = pod.Spec.NodeName
	}
	switch pod.Status.Phase {
	case corev1.PodSucceeded:
		if !executedProbe(pod, desired) {
			check.Status.Phase, check.Status.Message = failed, "The completed Pod did not execute the requested probe configuration"
			return nil
		}
		if operation == "write" {
			check.Status.Phase, check.Status.Message = verifying, "Marker written. Releasing the writer before remounting the PVC"
		} else {
			check.Status.Phase = succeeded
			check.Status.Message = "Runtime probe exited successfully"
			if operation == "read" {
				check.Status.Message = "Read the original marker in a second Pod on the same PVC"
			}
		}
	case corev1.PodFailed:
		check.Status.Phase, check.Status.Message = failed, podMessage(pod)
	default:
		check.Status.Message = podMessage(pod)
	}
	return nil
}

// Admission may alter the class, command or mount. Only attest the requested path.
func executedProbe(pod, desired *corev1.Pod) bool {
	if desired.Spec.RuntimeClassName != nil && ptr.Deref(pod.Spec.RuntimeClassName, "") != *desired.Spec.RuntimeClassName {
		return false
	}
	want := desired.Spec.Containers[0]
	for _, c := range pod.Spec.Containers {
		if c.Name != want.Name {
			continue
		}
		if c.Image != want.Image || !slices.Equal(c.Command, want.Command) || !slices.Equal(c.Args, want.Args) {
			return false
		}
		if len(want.VolumeMounts) > 0 {
			mount := want.VolumeMounts[0]
			if !slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
				return m.Name == mount.Name && m.MountPath == mount.MountPath && m.ReadOnly == mount.ReadOnly && m.SubPath == "" && m.SubPathExpr == ""
			}) || !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
				return v.Name == mount.Name && v.PersistentVolumeClaim != nil && *v.PersistentVolumeClaim == *desired.Spec.Volumes[0].PersistentVolumeClaim
			}) {
				return false
			}
		}
		return slices.ContainsFunc(pod.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
			return s.Name == c.Name && s.State.Terminated != nil && s.State.Terminated.ExitCode == 0
		})
	}
	return false
}

func podMessage(pod *corev1.Pod) string {
	for _, c := range pod.Status.ContainerStatuses {
		if c.Name == "probe" {
			if s := c.State.Waiting; s != nil {
				return s.Reason + " " + s.Message
			}
			if s := c.State.Terminated; s != nil {
				return fmt.Sprintf("Probe exited %d. %s %s", s.ExitCode, s.Reason, s.Message)
			}
		}
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
			return condition.Message
		}
	}
	return fmt.Sprintf("Pod %s: %s %s", pod.Name, pod.Status.Phase, pod.Status.Message)
}

// Direct GETs avoid a cluster-wide Pod informer. Names are unique per check UID.
func (r *reconciler) ensure(ctx context.Context, check *v1.ClusterCheck, desired, live client.Object, create bool) error {
	err := r.reader.Get(ctx, client.ObjectKeyFromObject(desired), live)
	if apierrors.IsNotFound(err) {
		if !create {
			return errClaimChanged
		}
		if err := r.Create(ctx, desired); err != nil {
			return err
		}
		err = r.reader.Get(ctx, client.ObjectKeyFromObject(desired), live)
	}
	if err == nil && !metav1.IsControlledBy(live, check) {
		return fmt.Errorf("%w: %s", errOwnership, live.GetName())
	}
	return err
}

func (r *reconciler) remove(ctx context.Context, check *v1.ClusterCheck, obj client.Object) (bool, error) {
	key := client.ObjectKeyFromObject(obj)
	obj.SetOwnerReferences(nil)
	if err := r.reader.Get(ctx, key, obj); err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, check) {
		return false, errOwnership
	}
	if obj.GetDeletionTimestamp() == nil {
		err := r.Delete(ctx, obj, client.Preconditions{UID: ptr.To(obj.GetUID()), ResourceVersion: ptr.To(obj.GetResourceVersion())})
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	return false, nil
}

func (r *reconciler) cleanup(ctx context.Context, check *v1.ClusterCheck) (ctrl.Result, error) {
	objects := []client.Object{&corev1.Pod{ObjectMeta: metadata(check, "runtime")}}
	if check.Spec.Type == "Storage" {
		objects = []client.Object{&corev1.Pod{ObjectMeta: metadata(check, "write")}, &corev1.Pod{ObjectMeta: metadata(check, "read")}, claim(check)}
	}
	for _, obj := range objects {
		gone, err := r.remove(ctx, check, obj)
		if errors.Is(err, errOwnership) {
			continue // Leave colliding resources untouched.
		}
		if err != nil {
			return ctrl.Result{}, err
		}
		if !gone {
			return ctrl.Result{RequeueAfter: poll}, nil
		}
	}
	return ctrl.Result{}, nil
}
