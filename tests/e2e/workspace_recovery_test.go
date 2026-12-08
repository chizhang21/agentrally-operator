//go:build e2e

package e2e_test

import (
	"os"
	"path/filepath"
	"testing"

	v1 "agentrally/operator/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// File-level restore in an isolated Kind cluster. This is not a CSI snapshot or node fencing test.
func TestWorkspaceRecoveryDrill(t *testing.T) {
	kube, kubeconfig := e2eClient(t)
	ctx := t.Context()
	group := readyGroup(t, ctx, kube, "recovery-drill")
	definition, first := testAgent(group, "writer", "sleep 3600")
	first.Spec.Workspace = &v1.WorkspaceMount{
		MountPath: "/workspace",
		VolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("32Mi")}},
		},
	}
	if selected := os.Getenv("E2E_RUNTIME_CLASS"); selected != "" {
		definition.Spec.Container.RuntimeClassName = &selected
	}
	if selected := os.Getenv("E2E_RECOVERY_STORAGE_CLASS"); selected != "" {
		first.Spec.Workspace.VolumeClaimTemplate.StorageClassName = &selected
	}
	create(t, ctx, kube, definition)
	create(t, ctx, kube, first)
	readyAgent(t, ctx, kube, first)
	ns := first.Namespace
	marker := string(first.UID)
	execPod(t, kubeconfig, ns, first.Status.PodName, "sh", "-ec", `printf %s "$1" > /workspace/receipt; sync`, "sh", marker)
	backup := filepath.Join(t.TempDir(), "receipt")
	kubectl(t, kubeconfig, "-n", ns, "cp", first.Status.PodName+":/workspace/receipt", backup)
	if data, err := os.ReadFile(backup); err != nil || string(data) != marker {
		t.Fatal("off-cluster backup does not match receipt", err)
	}
	oldPod, oldClaim := first.Status.PodUID, first.Status.VolumeClaimUIDs["agentrally-workspace"]
	if oldPod == "" || oldClaim == "" {
		t.Fatal("workspace identity not recorded")
	}
	kubectl(t, kubeconfig, "-n", "agentrally-system", "rollout", "restart", "deployment/agentrally-operator")
	kubectl(t, kubeconfig, "-n", "agentrally-system", "rollout", "status", "deployment/agentrally-operator", "--timeout=180s")
	kubectl(t, kubeconfig, "-n", ns, "delete", "pod", first.Status.PodName, "--wait=true", "--timeout=120s")
	await(t, "recovered execution on original workspace", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(first), first)
		return first.Status.PodUID != "" && first.Status.PodUID != oldPod && first.Status.VolumeClaimUIDs["agentrally-workspace"] == oldClaim && conditionTrue(first.Status.Conditions, "Ready", first.Generation), err
	})
	if got := execPod(t, kubeconfig, ns, first.Status.PodName, "cat", "/workspace/receipt"); got != marker {
		t.Fatal("Pod replacement lost receipt")
	}
	restored := &v1.AgentInstance{}
	restored.Namespace, restored.Name, restored.Spec = ns, "restored", *first.Spec.DeepCopy()
	if err := kube.Delete(ctx, first); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, first)
	create(t, ctx, kube, restored)
	readyAgent(t, ctx, kube, restored)
	if uid := restored.Status.VolumeClaimUIDs["agentrally-workspace"]; uid == "" || uid == oldClaim {
		t.Fatal("restore must use fresh storage")
	}
	execPod(t, kubeconfig, ns, restored.Status.PodName, "test", "!", "-e", "/workspace/receipt")
	kubectl(t, kubeconfig, "-n", ns, "cp", backup, restored.Status.PodName+":/workspace/receipt", "--no-preserve")
	if got := execPod(t, kubeconfig, ns, restored.Status.PodName, "cat", "/workspace/receipt"); got != marker {
		t.Fatal("restored workspace differs from backup")
	}
	removeScenarioGroup(t, kube, group)
}
