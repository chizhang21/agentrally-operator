//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/sandbox"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestExecutionDiagnostics(t *testing.T) {
	kube, _ := e2eClient(t)
	ctx := t.Context()
	group := readyGroup(t, ctx, kube, "execution-diagnostics")
	definition, instance := testAgent(group, "unready", "sleep 3600")
	const canary = "probe-output-must-not-enter-operator-diagnostics"
	definition.Spec.Container.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
		Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "printf " + canary + "; exit 1"}},
	}, PeriodSeconds: 1, FailureThreshold: 1}
	create(t, ctx, kube, definition)
	create(t, ctx, kube, instance)
	await(t, "real readiness failure with safe Instance diagnostics", func() (bool, error) {
		if err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance); err != nil {
			return false, err
		}
		available := meta.FindStatusCondition(instance.Status.Conditions, "Available")
		if available == nil || available.Status != metav1.ConditionFalse || available.Reason != "ContainersNotReady" || available.ObservedGeneration != instance.Generation ||
			meta.IsStatusConditionTrue(instance.Status.Conditions, "Ready") || instance.Status.PodUID == "" || instance.Status.SandboxUID == "" {
			return false, nil
		}
		pod := &corev1.Pod{}
		if err := kube.Get(ctx, client.ObjectKey{Namespace: instance.Namespace, Name: instance.Status.PodName}, pod); err != nil {
			return false, err
		}
		current := sandbox.Object()
		if err := kube.Get(ctx, client.ObjectKey{Namespace: instance.Namespace, Name: instance.Status.SandboxName}, current); err != nil {
			return false, err
		}
		owner := metav1.GetControllerOf(pod)
		if current.GetUID() != instance.Status.SandboxUID || owner == nil || owner.UID != current.GetUID() ||
			owner.APIVersion != sandbox.GroupVersion.String() || owner.Kind != "Sandbox" {
			return false, fmt.Errorf("execution identity does not match the observed Sandbox and Pod ownership")
		}
		agentRunning := false
		for _, container := range pod.Status.ContainerStatuses {
			if container.Name == "agent" && container.State.Running != nil && !container.Ready {
				agentRunning = true
			}
		}
		if string(pod.UID) != instance.Status.PodUID || pod.Status.Phase != corev1.PodRunning || !agentRunning {
			return false, nil
		}
		events := &corev1.EventList{}
		if err := kube.List(ctx, events, client.InNamespace(instance.Namespace)); err != nil {
			return false, err
		}
		probeFailed, diagnosed := false, false
		for _, event := range events.Items {
			if event.InvolvedObject.UID == pod.UID && event.Reason == "Unhealthy" && strings.Contains(event.Message, canary) {
				probeFailed = true
			}
			if event.InvolvedObject.UID == instance.UID {
				if strings.Contains(event.Message, canary) {
					t.Fatal("Operator Event exposed raw probe output")
				}
				diagnosed = diagnosed || event.Reason == available.Reason
			}
		}
		status, err := json.Marshal(instance.Status)
		if err != nil {
			return false, err
		}
		if strings.Contains(string(status), canary) {
			t.Fatal("Instance status exposed raw probe output")
		}
		return probeFailed && diagnosed, nil
	})
	oldRevision, oldPod, oldSandbox := instance.Status.Definition.Revision, instance.Status.PodUID, instance.Status.SandboxUID
	definition.Spec.Container.ReadinessProbe.Exec.Command = []string{"true"}
	update(t, ctx, kube, definition)
	await(t, "fixed readiness configuration published", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(definition), definition)
		return definition.Status.CurrentRevision != oldRevision && conditionTrue(definition.Status.Conditions, "Ready", definition.Generation), err
	})
	if err := kube.Get(ctx, client.ObjectKeyFromObject(instance), instance); err != nil {
		t.Fatal(err)
	}
	if instance.Status.PodUID != oldPod || instance.Status.Definition.Revision != oldRevision || meta.IsStatusConditionTrue(instance.Status.Conditions, "Ready") {
		t.Fatal("publishing a fixed probe implicitly upgraded or marked the old execution ready")
	}
	instance.Spec.Revision = definition.Status.CurrentRevision
	update(t, ctx, kube, instance)
	readyAgent(t, ctx, kube, instance)
	if instance.Status.PodUID == oldPod || instance.Status.SandboxUID != oldSandbox || instance.Status.Definition.Revision != definition.Status.CurrentRevision {
		t.Fatal("explicit upgrade did not repair the process in the same Sandbox")
	}
	if err := kube.Delete(ctx, instance); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, instance)
	awaitExecutionRemoved(t, ctx, kube, group.Status.Namespace)
	deleteDefinitions(t, ctx, kube, group)
	if err := kube.Delete(ctx, group); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, group)
}

func TestNetworkPolicyTraffic(t *testing.T) {
	if os.Getenv("E2E_CNI") != "cilium" {
		t.Skip("enable with E2E_CNI=cilium make e2e")
	}
	kube, kubeconfig := e2eClient(t)
	ctx := context.Background()
	group := readyGroup(t, ctx, kube, "network-probe")
	serverDefinition, server := testAgent(group, "server", "mkdir -p /tmp/www; printf probe-ok > /tmp/www/index.html; exec httpd -f -p 8080 -h /tmp/www")
	serverDefinition.Spec.Container.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromInt32(8080)}}, PeriodSeconds: 1}
	callerDefinition, caller := testAgent(group, "caller", "sleep 3600")
	create(t, ctx, kube, serverDefinition)
	create(t, ctx, kube, server)
	create(t, ctx, kube, callerDefinition)
	create(t, ctx, kube, caller)
	readyAgent(t, ctx, kube, server)
	readyAgent(t, ctx, kube, caller)
	pod := &corev1.Pod{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: server.Namespace, Name: server.Status.PodName}, pod); err != nil {
		t.Fatal(err)
	}
	url := "http://" + pod.Status.PodIP + ":8080/"
	probe := func(want string, consecutive int) {
		t.Helper()
		matches := 0
		await(t, "traffic "+want, func() (bool, error) {
			probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			command := exec.CommandContext(probeCtx, "kubectl", "--kubeconfig", kubeconfig, "-n", caller.Namespace, "exec", caller.Status.PodName, "--",
				"sh", "-c", `if wget -q -T 1 -O /tmp/probe-response "$1" 2>/dev/null; then cat /tmp/probe-response; else printf denied; fi`, "probe", url)
			out, err := command.CombinedOutput()
			if err != nil {
				return false, fmt.Errorf("test client exec: %w: %s", err, out)
			}
			if strings.TrimSpace(string(out)) == want {
				matches++
			} else {
				matches = 0
			}
			return matches >= consecutive, nil
		})
	}
	t.Log("Baseline: application traffic succeeds before isolation")
	probe("probe-ok", 1)
	group.Spec.NetworkPolicy = &networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{}, PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}}
	update(t, ctx, kube, group)
	t.Log("Deny: the Group policy blocks three consecutive new connections")
	probe("denied", 3)
	group.Spec.NetworkPolicy.Ingress = []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}, Ports: []networkingv1.NetworkPolicyPort{{Port: ptr.To(intstr.FromInt32(8080))}}}}
	update(t, ctx, kube, group)
	t.Log("Allow: the updated Group policy permits the same application path")
	probe("probe-ok", 3)
	report := &v1.ClusterCapabilities{}
	if err := kube.Get(ctx, client.ObjectKey{Name: "cluster"}, report); err != nil {
		t.Fatal(err)
	}
	if report.Status.NetworkPolicy == nil || report.Status.NetworkPolicy.Status != "Supported" || report.Status.NetworkPolicy.EnforcementVerified {
		t.Fatal("passive report did not preserve the configuration/probe boundary", report.Status.NetworkPolicy)
	}
	for _, claim := range []*v1.AgentInstance{server, caller} {
		if err := kube.Delete(ctx, claim); err != nil {
			t.Fatal(err)
		}
		awaitDeleted(t, ctx, kube, claim)
	}
	awaitExecutionRemoved(t, ctx, kube, group.Status.Namespace)
	deleteDefinitions(t, ctx, kube, group)
	if err := kube.Delete(ctx, group); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, group)
}
