package clustercheck

import (
	"errors"
	"testing"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/testutil"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestStorageCheckRejectsAndPreservesForeignClaim(t *testing.T) {
	check := &v1.ClusterCheck{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "checks", UID: "check-uid"},
		Spec:   v1.ClusterCheckSpec{Type: "Storage", StorageClassName: "standard"},
		Status: v1.ClusterCheckStatus{Phase: verifying, ClaimUID: "original-pvc"}}
	foreign := claim(check)
	foreign.OwnerReferences = nil
	foreign.UID = "foreign-pvc"
	kube, _ := testutil.Client(t, foreign)
	r := reconciler{Client: kube, reader: kube}

	if err := r.advance(t.Context(), check); !errors.Is(err, errOwnership) {
		t.Fatalf("expected ownership conflict before mounting the claim, got %v", err)
	}
	if _, err := r.cleanup(t.Context(), check); err != nil {
		t.Fatal(err)
	}
	got := &corev1.PersistentVolumeClaim{}
	if err := kube.Get(t.Context(), client.ObjectKeyFromObject(foreign), got); err != nil || got.UID != foreign.UID {
		t.Fatalf("cleanup affected a foreign claim: %v", err)
	}
}

func TestSuccessfulPodWithChangedProbeCannotVerifyRequestedClassOrVolume(t *testing.T) {
	check := &v1.ClusterCheck{ObjectMeta: metav1.ObjectMeta{UID: "check-uid"}, Spec: v1.ClusterCheckSpec{Type: "Storage", RuntimeClassName: "requested"}}
	desired := probePod(check, "operator", "read")
	pod := desired.DeepCopy()
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "probe", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}}}
	if !executedProbe(pod, desired) {
		t.Fatal("expected the requested probe to match")
	}
	pod.Spec.RuntimeClassName = ptr.To("other")
	if executedProbe(pod, desired) {
		t.Fatal("verified a different runtime")
	}
	pod.Spec.RuntimeClassName = desired.Spec.RuntimeClassName
	pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "substituted"
	if executedProbe(pod, desired) {
		t.Fatal("verified a read from a different claim")
	}
}
