//go:build e2e

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/sandbox"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestRuntimePolicyAndExplicitLifecycle(t *testing.T) {
	kube, kubeconfig := e2eClient(t)
	ctx := context.Background()
	group := readyGroup(t, ctx, kube, "runtime-policy")
	class := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "policy-runc"}, Handler: "runc"}
	create(t, ctx, kube, class)
	t.Cleanup(func() { _ = kube.Delete(ctx, class) })
	group.Spec.ExecutionPolicy = &v1.ExecutionPolicy{AllowedRuntimeClasses: []string{class.Name}, RequireImageDigest: true}
	update(t, ctx, kube, group)
	definition, instance := testAgent(group, "idle-agent", agentCommand("v1"))
	definition.Spec.Template = "assistant"
	definition.Spec.Container.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromInt32(8080)}}, PeriodSeconds: 1}
	instance.Spec.Workspace = &v1.WorkspaceMount{MountPath: "/workspace", VolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{
		AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("32Mi")}}}}
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	await(t, "missing RuntimeClass denied", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance)
		condition := meta.FindStatusCondition(instance.Status.Conditions, "CapabilityValidated")
		return condition != nil && condition.Reason == "RuntimeClassDenied" && instance.Status.Provisioning == nil, err
	})
	digest := workloadDigest(t)
	definition.Spec.Container.RuntimeClassName, definition.Spec.Container.Image = &class.Name, digest
	update(t, ctx, kube, definition)
	previous := instance.Status.Definition.Revision
	await(t, "digest-pinned definition published", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(definition), definition)
		return definition.Status.CurrentRevision != previous && conditionTrue(definition.Status.Conditions, "Ready", definition.Generation), err
	})
	instance.Spec.Revision, instance.Spec.RestartToken = definition.Status.CurrentRevision, "accept-pinned-definition"
	update(t, ctx, kube, instance)
	readyAgent(t, ctx, kube, instance)
	accepted, execution := instance.Status.Definition.Revision, instance.Status.SandboxUID
	execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "sh", "-ec", "printf idle-retained > /workspace/canary; sync")
	var resume []time.Duration
	for attempt := range 3 {
		oldPod := instance.Status.PodUID
		instance.Spec.OperatingMode = sandbox.Suspended
		update(t, ctx, kube, instance)
		await(t, "explicit suspension", func() (bool, error) {
			err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance)
			return conditionTrue(instance.Status.Conditions, "Suspended", instance.Generation), err
		})
		if attempt == 0 {
			definition.Spec.Container.Args = []string{agentCommand("v2")}
			update(t, ctx, kube, definition)
			await(t, "new version while idle", func() (bool, error) {
				err := kube.Get(ctx, client.ObjectKeyFromObject(definition), definition)
				return definition.Status.CurrentRevision != accepted, err
			})
		}
		start := time.Now()
		instance.Spec.OperatingMode = sandbox.Running
		update(t, ctx, kube, instance)
		await(t, "explicit resume with a new process", func() (bool, error) {
			err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance)
			return conditionTrue(instance.Status.Conditions, "Ready", instance.Generation) && instance.Status.PodUID != oldPod, err
		})
		resume = append(resume, time.Since(start))
		if instance.Status.SandboxUID != execution || instance.Status.Definition.Revision != accepted {
			t.Fatal("explicit resume replaced execution or upgraded the accepted version")
		}
		if got := execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "cat", "/workspace/canary"); got != "idle-retained" {
			t.Fatal("idle suspension lost workspace data", got)
		}
		if got := execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "cat", "/tmp/www/index.html"); got != "v1" {
			t.Fatal("wake-up ran a new application version", got)
		}
	}
	logLatencySamples(t, "resume-observed", resume)
	instance.Spec.OperatingMode = sandbox.Suspended
	update(t, ctx, kube, instance)
	await(t, "suspension before explicit deletion", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance)
		return conditionTrue(instance.Status.Conditions, "Suspended", instance.Generation), err
	})
	if err := kube.Delete(ctx, instance); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, instance)
	awaitExecutionRemoved(t, ctx, kube, instance.Namespace)
	deleteDefinitions(t, ctx, kube, group)
	if err := kube.Delete(ctx, group); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, group)
}

func TestRuntimeSelectionAndFailures(t *testing.T) {
	kube, kubeconfig := e2eClient(t)
	ctx := t.Context()
	group := readyGroup(t, ctx, kube, "runtime-selection")

	t.Log("No RuntimeClass selection uses the actual node default")
	definition, instance := testAgent(group, "node-default", "sleep 3600")
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	readyAgent(t, ctx, kube, instance)
	pod := &corev1.Pod{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: instance.Namespace, Name: instance.Status.PodName}, pod); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.RuntimeClassName != nil || string(pod.UID) != instance.Status.PodUID {
		t.Fatal("default execution was assigned a different RuntimeClass or Pod")
	}
	verifyRestrictedProcess(t, kubeconfig, instance)

	t.Log("Missing and disallowed RuntimeClasses fail before allocation")
	definition, instance = testAgent(group, "missing-runtime", "sleep 3600")
	definition.Spec.Container.RuntimeClassName = ptr.To("not-installed")
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	waitInstanceReason(t, kube, instance, "RuntimeClassNotFound")
	assertNoAllocation(t, kube, instance)
	usable := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "opaque-runc", Annotations: map[string]string{
		"arally.io/runtime-classification": `{"version":"v1","family":"test-runc","category":"Unknown","imageContract":"LinuxOCI"}`,
	}}, Handler: "runc"}
	broken := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "unavailable-handler"}, Handler: "agentrally-uninstalled"}
	outside := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "outside-policy"}, Handler: "runc"}
	for _, class := range []*nodev1.RuntimeClass{usable, broken, outside} {
		create(t, ctx, kube, class)
	}
	group.Spec.ExecutionPolicy = &v1.ExecutionPolicy{AllowedRuntimeClasses: []string{usable.Name, broken.Name}}
	update(t, ctx, kube, group)
	definition, instance = testAgent(group, "disallowed-runtime", "sleep 3600")
	definition.Spec.Container.RuntimeClassName = &outside.Name
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	waitInstanceReason(t, kube, instance, "RuntimeClassDenied")
	assertNoAllocation(t, kube, instance)

	t.Log("Unknown isolation classification does not block an allowed, working handler")
	report := &v1.ClusterCapabilities{}
	await(t, "Unknown runtime classification observed", func() (bool, error) {
		if err := kube.Get(ctx, client.ObjectKey{Name: "cluster"}, report); err != nil {
			return false, err
		}
		for _, observed := range report.Status.Runtimes {
			if observed.Name == usable.Name {
				return observed.Category == "Unknown" && observed.Status == "Unknown", nil
			}
		}
		return false, nil
	})
	definition, instance = testAgent(group, "selected-runtime", "sleep 3600")
	definition.Spec.Container.RuntimeClassName = &usable.Name
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	readyAgent(t, ctx, kube, instance)
	if err := kube.Get(ctx, client.ObjectKey{Namespace: instance.Namespace, Name: instance.Status.PodName}, pod); err != nil {
		t.Fatal(err)
	}
	if string(pod.UID) != instance.Status.PodUID || ptr.Deref(pod.Spec.RuntimeClassName, "") != usable.Name {
		t.Fatal("selected RuntimeClass was not preserved on the actual Pod")
	}
	verifyRestrictedProcess(t, kubeconfig, instance)

	t.Log("A configured but absent handler produces a real kubelet failure without fallback")
	definition, instance = testAgent(group, "unavailable-runtime", "sleep 3600")
	definition.Spec.Container.RuntimeClassName = &broken.Name
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	waitInstanceReason(t, kube, instance, "PodSandboxCreationFailed")
	if err := kube.Get(ctx, client.ObjectKey{Namespace: instance.Namespace, Name: instance.Status.PodName}, pod); err != nil {
		t.Fatal(err)
	}
	if string(pod.UID) != instance.Status.PodUID || ptr.Deref(pod.Spec.RuntimeClassName, "") != broken.Name || pod.Status.Phase != corev1.PodPending {
		t.Fatal("failed runtime execution was replaced, changed class or started", pod.Status.Phase)
	}
	await(t, "kubelet failure belongs to the observed Pod UID", func() (bool, error) {
		events := &corev1.EventList{}
		if err := kube.List(ctx, events, client.InNamespace(instance.Namespace)); err != nil {
			return false, err
		}
		for _, event := range events.Items {
			if event.InvolvedObject.UID == pod.UID && (event.Reason == "FailedCreatePodSandBox" || event.Reason == "FailedCreatePodSandbox") {
				return true, nil
			}
		}
		return false, nil
	})
	removeScenarioGroup(t, kube, group)
	for _, class := range []*nodev1.RuntimeClass{usable, broken, outside} {
		if err := kube.Delete(ctx, class); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGroupSpareBudget(t *testing.T) {
	kube, _ := e2eClient(t)
	ctx := context.Background()
	group := readyGroup(t, ctx, kube, "spare-budget")
	group.Spec.Prewarming = &v1.PrewarmingPolicy{Replicas: 2}
	update(t, ctx, kube, group)
	var instances []*v1.AgentInstance
	for _, name := range []string{"first", "second"} {
		definition, instance := testAgent(group, name, "sleep 3600")
		definition.Spec.Prewarming = &v1.DefinitionPrewarmingPolicy{Replicas: 2}
		definition.Spec.Container.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"true"}}}}
		create(t, ctx, kube, definition)
		create(t, ctx, kube, instance)
		instances = append(instances, instance)
	}
	for _, instance := range instances {
		readyAgent(t, ctx, kube, instance)
	}
	await(t, "two ready spares across two configurations", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(group), group)
		return group.Status.Summary != nil && group.Status.Summary.Pools.DesiredSpareReplicas == 2 && group.Status.Summary.Pools.ReadySpareReplicas == 2 && conditionTrue(group.Status.Conditions, "CapacityReady", group.Generation), err
	})
	for _, instance := range instances {
		if err := kube.Delete(ctx, instance); err != nil {
			t.Fatal(err)
		}
		awaitDeleted(t, ctx, kube, instance)
	}
	deleteDefinitions(t, ctx, kube, group)
	if err := kube.Delete(ctx, group); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, group)
}

func TestKataRuntimeLifecycle(t *testing.T) {
	name := os.Getenv("E2E_RUNTIME_CLASS")
	if name == "" {
		if os.Getenv("E2E_KATA_CONTEXT") != "" || os.Getenv("E2E_KATA_API_SERVER") != "" {
			t.Fatal("the live Kata profile requires E2E_RUNTIME_CLASS")
		}
		t.Skip("set E2E_RUNTIME_CLASS with an installed Kata runtime")
	}
	kube, kubeconfig := kataE2EClient(t)
	ctx := context.Background()
	class := &nodev1.RuntimeClass{}
	if err := kube.Get(ctx, client.ObjectKey{Name: name}, class); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(class.Handler), "kata") {
		t.Fatal("Kata profile requires an actual Kata runtime handler, not a runc alias")
	}
	storageClass := os.Getenv("E2E_KATA_STORAGE_CLASS")
	if os.Getenv("E2E_KATA_CONTEXT") != "" {
		if storageClass == "" {
			t.Fatal("the live Kata profile requires E2E_KATA_STORAGE_CLASS for disposable workspace storage")
		}
		storage := &storagev1.StorageClass{}
		if err := kube.Get(ctx, client.ObjectKey{Name: storageClass}, storage); err != nil {
			t.Fatal(err)
		}
		if storage.ReclaimPolicy == nil || *storage.ReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
			t.Fatal("the live Kata workspace StorageClass must use reclaimPolicy Delete")
		}
	}
	groupName := fmt.Sprintf("kata-e2e-%d", time.Now().UnixNano())
	t.Logf("Creating isolated Kata Group %s on the verified target", groupName)
	group := readyGroup(t, ctx, kube, groupName)
	group.Spec.ExecutionPolicy = &v1.ExecutionPolicy{AllowedRuntimeClasses: []string{name}}
	update(t, ctx, kube, group)
	definition, instance := testAgent(group, "kata", "sleep 3600")
	definition.Spec.Container.RuntimeClassName = &name
	instance.Spec.Workspace = &v1.WorkspaceMount{MountPath: "/workspace", VolumeClaimTemplate: &corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("32Mi")}}}}
	if storageClass != "" {
		instance.Spec.Workspace.VolumeClaimTemplate.StorageClassName = &storageClass
	}
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	readyAgent(t, ctx, kube, instance)
	t.Logf("Selected Kata handler %s executed with kernel %s", class.Handler, execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "uname", "-r"))
	t.Logf("Kata namespace=%s InstanceUID=%s SandboxUID=%s PodUID=%s", instance.Namespace, instance.UID, instance.Status.SandboxUID, instance.Status.PodUID)
	execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "sh", "-ec", "printf kata-workspace > /workspace/canary; sync")
	oldPod := instance.Status.PodUID
	instance.Spec.OperatingMode = sandbox.Suspended
	update(t, ctx, kube, instance)
	await(t, "Kata suspension and Pod removal", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance)
		return conditionTrue(instance.Status.Conditions, "Suspended", instance.Generation), err
	})
	instance.Spec.OperatingMode = sandbox.Running
	update(t, ctx, kube, instance)
	readyAgent(t, ctx, kube, instance)
	if instance.Status.PodUID == oldPod {
		t.Fatal("Kata resume did not recreate the process")
	}
	if got := execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "cat", "/workspace/canary"); got != "kata-workspace" {
		t.Fatal("Kata resume lost workspace state", got)
	}
	sandboxUID, pvcUID := instance.Status.SandboxUID, allocatedWorkspace(t, ctx, kube, instance).UID
	oldPod = instance.Status.PodUID
	instance.Spec.RestartToken = "restart-kata-execution"
	update(t, ctx, kube, instance)
	await(t, "Kata restart", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance)
		return instance.Status.LastRestartToken == instance.Spec.RestartToken && conditionTrue(instance.Status.Conditions, "Ready", instance.Generation), err
	})
	pod := &corev1.Pod{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: instance.Namespace, Name: instance.Status.PodName}, pod); err != nil {
		t.Fatal(err)
	}
	if instance.Status.SandboxUID != sandboxUID || allocatedWorkspace(t, ctx, kube, instance).UID != pvcUID || instance.Status.PodUID == oldPod {
		t.Fatal("Kata restart did not preserve allocation and replace only the Pod")
	}
	if got := execPod(t, kubeconfig, instance.Namespace, instance.Status.PodName, "cat", "/workspace/canary"); got != "kata-workspace" {
		t.Fatal("Kata restart lost workspace state", got)
	}
	const hold = "e2e.arally.io/hold-cleanup"
	changePodFinalizer(t, ctx, kube, pod, hold, true)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		current := &corev1.Pod{}
		if err := kube.Get(cleanupCtx, client.ObjectKeyFromObject(pod), current); apierrors.IsNotFound(err) {
			return
		} else if err != nil {
			t.Error("inspect test cleanup hold", err)
			return
		}
		if current.UID == pod.UID && slices.Contains(current.Finalizers, hold) {
			changePodFinalizer(t, cleanupCtx, kube, current, hold, false)
		}
	})
	if err := kube.Delete(ctx, instance); err != nil {
		t.Fatal(err)
	}
	if err := wait.PollUntilContextTimeout(t.Context(), time.Second, 7*time.Minute, true, func(context.Context) (bool, error) {
		if err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance); err != nil {
			return false, err
		}
		condition := meta.FindStatusCondition(instance.Status.Conditions, "CleanupReady")
		return condition != nil && strings.HasSuffix(condition.Reason, "Stalled"), nil
	}); err != nil {
		t.Fatal("held Kata cleanup was not diagnosed", err)
	}
	changePodFinalizer(t, ctx, kube, pod, hold, false)
	awaitDeleted(t, ctx, kube, instance)
	awaitExecutionRemoved(t, ctx, kube, group.Status.Namespace)
	deleteDefinitions(t, ctx, kube, group)
	if err := kube.Delete(ctx, group); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, group)
}

func changePodFinalizer(t *testing.T, ctx context.Context, kube client.Client, pod *corev1.Pod, name string, present bool) {
	t.Helper()
	uid := pod.UID
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := kube.Get(ctx, client.ObjectKeyFromObject(pod), pod); err != nil {
			return err
		}
		if pod.UID != uid {
			t.Fatal("execution Pod changed during cleanup hold")
		}
		if present && !slices.Contains(pod.Finalizers, name) {
			pod.Finalizers = append(pod.Finalizers, name)
		}
		if !present {
			pod.Finalizers = slices.DeleteFunc(pod.Finalizers, func(value string) bool { return value == name })
		}
		return kube.Update(ctx, pod)
	}); err != nil {
		t.Fatal(err)
	}
}
