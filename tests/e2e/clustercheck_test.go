//go:build e2e

package e2e_test

import (
	"strings"
	"testing"

	v1 "agentrally/operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestClusterChecks(t *testing.T) {
	kube, _ := e2eClient(t)
	ctx := t.Context()
	rc := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "check-runc"}, Handler: "runc"}
	create(t, ctx, kube, rc)
	defer func() { _ = kube.Delete(ctx, rc) }()

	run := func(ns, name string, spec v1.ClusterCheckSpec, phase string) *v1.ClusterCheck {
		t.Helper()
		check := &v1.ClusterCheck{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Spec: spec}
		create(t, ctx, kube, check)
		await(t, name+" probe result", func() (bool, error) {
			if err := kube.Get(ctx, client.ObjectKeyFromObject(check), check); err != nil {
				return false, err
			}
			if check.Status.CompletedAt == nil {
				return false, nil
			}
			if check.Status.Phase != phase {
				t.Fatalf("%s probe: %+v", name, check.Status)
			}
			return true, nil
		})
		return check
	}
	const ns = "agentrally-system"
	runtimeSpec := v1.ClusterCheckSpec{Type: "Runtime", RuntimeClassName: rc.Name}
	runtime := run(ns, "run", runtimeSpec, "Succeeded")
	if runtime.Status.NodeName == "" {
		t.Fatal("runtime success without a scheduled node")
	}
	storage := run(ns, "remount", v1.ClusterCheckSpec{Type: "Storage", StorageClassName: "standard", RuntimeClassName: rc.Name}, "Succeeded")
	if storage.Status.ClaimUID == "" {
		t.Fatal("storage success without a recorded PVC identity")
	}
	await(t, "completed checks release all temporary resources", func() (bool, error) {
		pods := &corev1.PodList{}
		if err := kube.List(ctx, pods, client.InNamespace(ns)); err != nil {
			return false, err
		}
		for _, p := range pods.Items {
			if metav1.IsControlledBy(&p, runtime) || metav1.IsControlledBy(&p, storage) {
				return false, nil
			}
		}
		claims := &corev1.PersistentVolumeClaimList{}
		if err := kube.List(ctx, claims, client.InNamespace(ns)); err != nil {
			return false, err
		}
		for _, p := range claims.Items {
			if p.UID == storage.Status.ClaimUID {
				return false, nil
			}
		}
		return true, nil
	})
	storage.Spec.StorageClassName = "another-class"
	if err := kube.Update(ctx, storage); !apierrors.IsInvalid(err) {
		t.Fatalf("immutable check spec accepted or unexpected error: %v", err)
	}
	denied := run("default", "unbound", runtimeSpec, "Failed")
	if !strings.Contains(denied.Status.Message, "forbidden") {
		t.Fatal("expected namespace RBAC denial", denied.Status)
	}
}
