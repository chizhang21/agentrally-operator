package agentinstance

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/sandbox"
	"agentrally/operator/internal/testutil"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	nodev1 "k8s.io/api/node/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func setNetworkEvidence(g *v1.AgentGroup, status metav1.ConditionStatus) {
	now := metav1.Now()
	g.Status.NetworkPolicyObservedAt = &now
	meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{Type: "NetworkPolicySupported", ObservedGeneration: g.Generation, Status: status, Reason: "TestEvidence", Message: "test evidence"})
}

func TestCapabilitiesBlockMissingRuntimeAndRecover(t *testing.T) {
	g, ns, definition, w, source := testutil.Fixture()
	source.Spec.RuntimeClassName = ptr.To("kata")
	c, scheme := clientWithPublishedDefinitions(t, definition, nativeTemplate(definition, source), g, ns, w)
	r := &Reconciler{Client: c, Scheme: scheme}
	reconcileWithUpstreamSimulation(t, r, w)
	testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", metav1.ConditionFalse)
	if err := c.Get(ctx, client.ObjectKeyFromObject(w), sandbox.Object()); !apierrors.IsNotFound(err) {
		t.Fatal("created Sandbox with missing RuntimeClass", err)
	}
	rc := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "kata"}, Handler: "kata-qemu", Scheduling: &nodev1.Scheduling{NodeSelector: map[string]string{"pool": "agents"}}}
	if err := c.Create(ctx, rc); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", metav1.ConditionTrue)
	getSandbox(t, c, w)
}

func TestCapabilitiesRejectRawBlockWorkspaceWithoutWaitingForBinding(t *testing.T) {
	for _, mode := range []corev1.PersistentVolumeMode{corev1.PersistentVolumeBlock, corev1.PersistentVolumeFilesystem} {
		t.Run(string(mode), func(t *testing.T) {
			g, ns, definition, w, source := testutil.Fixture()
			w.Spec.Workspace = &v1.WorkspaceMount{VolumeClaimTemplate: ptr.To(workspaceVolumeSpec()), MountPath: "/workspace"}
			w.Spec.Workspace.VolumeClaimTemplate.VolumeMode = &mode
			w.Spec.Workspace.VolumeClaimTemplate.StorageClassName = ptr.To("nfs")
			sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs"}, Provisioner: "nfs.csi.k8s.io", VolumeBindingMode: ptr.To(storagev1.VolumeBindingWaitForFirstConsumer)}
			c, scheme := clientWithPublishedDefinitions(t, definition, nativeTemplate(definition, source), g, ns, w, sc)
			r := &Reconciler{Client: c, Scheme: scheme}
			reconcileWithUpstreamSimulation(t, r, w)
			err := c.Get(ctx, client.ObjectKeyFromObject(w), sandbox.Object())
			if mode == corev1.PersistentVolumeBlock {
				assertReason(t, getAgentInstance(t, c, w), "Ready", "InvalidConfiguration")
				if !apierrors.IsNotFound(err) {
					t.Fatal("block PVC used as directory", err)
				}
			} else {
				if err != nil {
					t.Fatal("first consumer was blocked", err)
				}
				testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", metav1.ConditionTrue)
			}
		})
	}
}

func TestRuntimeValidationDefersSchedulingToKubernetes(t *testing.T) {
	for _, scenario := range []string{"custom-handler", "selector-conflict"} {
		t.Run(scenario, func(t *testing.T) {
			g, ns, definition, w, source := testutil.Fixture()
			source.Spec.RuntimeClassName = ptr.To("kata")
			rc := &nodev1.RuntimeClass{
				ObjectMeta: metav1.ObjectMeta{Name: "kata"}, Handler: "custom-handler",
				Scheduling: &nodev1.Scheduling{NodeSelector: map[string]string{"pool": "agents"}},
			}
			if scenario == "selector-conflict" {
				source.Spec.NodeSelector = map[string]string{"pool": "other"}
			}
			c, scheme := clientWithPublishedDefinitions(t, definition, nativeTemplate(definition, source), g, ns, w, rc)
			r := &Reconciler{Client: c, Scheme: scheme}
			reconcileWithUpstreamSimulation(t, r, w)
			want := metav1.ConditionTrue
			if scenario == "selector-conflict" {
				want = metav1.ConditionFalse
			}
			testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", want)
			err := c.Get(ctx, client.ObjectKeyFromObject(w), sandbox.Object())
			if want == metav1.ConditionFalse && !apierrors.IsNotFound(err) {
				t.Fatal("contradictory selectors submitted", err)
			}
			if want != metav1.ConditionFalse && err != nil {
				t.Fatal("scheduling observation blocked allocation", err)
			}
		})
	}
}

func TestCapabilityChangesPreserveRunningSandboxAndPermitSuspension(t *testing.T) {
	g, ns, definition, w, source := testutil.Fixture()
	g.Spec.NetworkPolicy = &networkingv1.NetworkPolicySpec{}
	setNetworkEvidence(g, metav1.ConditionTrue)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "model-key", Namespace: w.Namespace}, Data: map[string][]byte{"key": []byte("test-key")}}
	definition.Spec.ModelProvider = &v1.ModelProvider{BaseURL: "https://models.example/v1", Model: "test", APIKeySecretRef: corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name}, Key: "key"}}
	c, scheme := clientWithPublishedDefinitions(t, definition, nativeTemplate(definition, source), g, ns, w, secret)
	r := &Reconciler{Client: c, Scheme: scheme}
	reconcileWithUpstreamSimulation(t, r, w)
	before := getSandbox(t, c, w)
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), g); err != nil {
		t.Fatal(err)
	}
	setNetworkEvidence(g, metav1.ConditionFalse)
	if err := c.Status().Update(ctx, g); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", metav1.ConditionFalse)
	if getSandbox(t, c, w).GetResourceVersion() != before.GetResourceVersion() {
		t.Fatal("capability change mutated running Sandbox")
	}
	// Reject a template change while preserving the existing instance.
	w = getAgentInstance(t, c, w)
	source.Spec.Containers[0].Image = "example/agent:v2"
	updateTemplate(t, c, w, source)
	if err := c.Update(ctx, w); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	if getSandbox(t, c, w).GetResourceVersion() != before.GetResourceVersion() {
		t.Fatal("incompatible reconfiguration replaced existing intent")
	}
	w = getAgentInstance(t, c, w)
	source.Spec.Containers[0].Image = "example/agent:v1"
	updateTemplate(t, c, w, source)
	// Missing credentials cannot prevent stopping an already-owned instance.
	w = getAgentInstance(t, c, w)
	if err := c.Delete(ctx, secret); err != nil {
		t.Fatal(err)
	}
	w.Spec.OperatingMode = sandbox.Suspended
	if err := c.Update(ctx, w); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	current, err := sandbox.Decode(getSandbox(t, c, w))
	if err != nil {
		t.Fatal(err)
	}
	if current.Spec.OperatingMode != sandbox.Suspended {
		t.Fatal("suspension blocked by dependencies")
	}
	testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "ConfigurationAccepted", metav1.ConditionFalse)
	w = getAgentInstance(t, c, w)
	secret.ResourceVersion = ""
	if err := c.Create(ctx, secret); err != nil {
		t.Fatal(err)
	}
	w.Spec.OperatingMode = sandbox.Running
	if err := c.Update(ctx, w); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	current, err = sandbox.Decode(getSandbox(t, c, w))
	if err != nil {
		t.Fatal(err)
	}
	if current.Spec.OperatingMode != sandbox.Suspended {
		t.Fatal("unsupported policy allowed resume")
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(g), g); err != nil {
		t.Fatal(err)
	}
	// A stale negative observation must not continue to block resume.
	g.Status.NetworkPolicyObservedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	if err := c.Status().Update(ctx, g); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	current, err = sandbox.Decode(getSandbox(t, c, w))
	if err != nil {
		t.Fatal(err)
	}
	if current.Spec.OperatingMode != sandbox.Running {
		t.Fatal("resume did not recover")
	}
	testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", metav1.ConditionUnknown)
}

func TestNativeVolumeModesAndBoundPVCWithRemovedClass(t *testing.T) {
	for _, scenario := range []string{"block-device", "filesystem-device", "missing-pvc", "bound-removed-class", "unbound-static-class"} {
		t.Run(scenario, func(t *testing.T) {
			g, ns, definition, w, source := testutil.Fixture()
			pod := &source.Spec
			pod.Volumes = []corev1.Volume{{Name: "mounted-data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}
			pod.Containers[0].VolumeDevices = []corev1.VolumeDevice{{Name: "mounted-data", DevicePath: "/dev/data"}}
			pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: w.Namespace}, Spec: corev1.PersistentVolumeClaimSpec{VolumeMode: ptr.To(corev1.PersistentVolumeBlock), StorageClassName: ptr.To("nfs")}}
			sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs"}, Provisioner: "nfs.csi.k8s.io"}
			objects := []client.Object{g, ns, w}
			want := metav1.ConditionTrue
			switch scenario {
			case "filesystem-device":
				pvc.Spec.VolumeMode = ptr.To(corev1.PersistentVolumeFilesystem)
				want = metav1.ConditionFalse
			case "missing-pvc":
				want = metav1.ConditionFalse
			case "bound-removed-class":
				pvc.Status.Phase = corev1.ClaimBound
			}
			if scenario != "missing-pvc" {
				objects = append(objects, pvc)
			}
			if scenario != "bound-removed-class" && scenario != "unbound-static-class" {
				objects = append(objects, sc)
			}
			c, scheme := clientWithPublishedDefinitions(t, append(objects, definition, nativeTemplate(definition, source))...)
			r := &Reconciler{Client: c, Scheme: scheme}
			reconcileWithUpstreamSimulation(t, r, w)
			testutil.Condition(t, getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated", want)
			err := c.Get(ctx, client.ObjectKeyFromObject(w), sandbox.Object())
			if want == metav1.ConditionFalse && !apierrors.IsNotFound(err) {
				t.Fatal("invalid volume submitted", err)
			}
			if want != metav1.ConditionFalse && err != nil {
				t.Fatal("usable storage blocked", err)
			}
		})
	}
}

func TestSandboxSchedulingFeedbackIsCurrentAndIndependentOfReady(t *testing.T) {
	g, ns, definition, w, source := testutil.Fixture()
	c, scheme := clientWithPublishedDefinitions(t, definition, nativeTemplate(definition, source), g, ns, w)
	r := &Reconciler{Client: c, Scheme: scheme}
	reconcileWithUpstreamSimulation(t, r, w)
	object := getSandbox(t, c, w)
	object.SetGeneration(3)
	if err := c.Update(ctx, object); err != nil {
		t.Fatal(err)
	}
	object = getSandbox(t, c, w)
	status := []metav1.Condition{
		{Type: "PodScheduled", Status: metav1.ConditionFalse, ObservedGeneration: 3, Reason: "Unschedulable", Message: "untrusted scheduling detail", LastTransitionTime: metav1.Now()},
		{Type: "Ready", Status: metav1.ConditionUnknown, ObservedGeneration: 3, Reason: "WaitingForPod", LastTransitionTime: metav1.Now()},
	}
	current, err := sandbox.Decode(object)
	if err != nil {
		t.Fatal(err)
	}
	current.Status.Conditions = status
	encoded, err := sandbox.Encode(current)
	if err != nil {
		t.Fatal(err)
	}
	object.Object["status"] = encoded.Object["status"]
	if err := c.Status().Update(ctx, object); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	observed := getAgentInstance(t, c, w)
	testutil.Condition(t, observed.Status.Conditions, "PodScheduled", metav1.ConditionFalse)
	testutil.Condition(t, observed.Status.Conditions, "Ready", metav1.ConditionUnknown)
	scheduled := meta.FindStatusCondition(observed.Status.Conditions, "PodScheduled")
	if scheduled.Reason != "Unschedulable" || scheduled.Message == "" || strings.Contains(scheduled.Message, "untrusted scheduling detail") || scheduled.ObservedGeneration != w.Generation {
		t.Fatalf("feedback lost: %+v", scheduled)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	if getAgentInstance(t, c, w).GetResourceVersion() != observed.GetResourceVersion() {
		t.Fatal("unchanged feedback rewrote status")
	}
	object = getSandbox(t, c, w)
	object.SetGeneration(4)
	if err := c.Update(ctx, object); err != nil {
		t.Fatal(err)
	}
	reconcileWithUpstreamSimulation(t, r, w)
	if meta.FindStatusCondition(getAgentInstance(t, c, w).Status.Conditions, "PodScheduled") != nil {
		t.Fatal("stale scheduling feedback retained")
	}
}

func TestPreflightReadFailureDoesNotHideConfirmedProblems(t *testing.T) {
	for _, missingPVC := range []bool{false, true} {
		name := "inconclusive-allows-allocation"
		if missingPVC {
			name = "confirmed-conflict-blocks-allocation"
		}
		t.Run(name, func(t *testing.T) {
			g, ns, definition, w, source := testutil.Fixture()
			source.Spec.RuntimeClassName = ptr.To("kata")
			if missingPVC {
				source.Spec.Volumes = append(source.Spec.Volumes, corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "missing"}}})
			}
			c, scheme := clientWithPublishedDefinitions(t, definition, nativeTemplate(definition, source), g, ns, w)
			reader := interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
				if _, ok := object.(*nodev1.RuntimeClass); ok {
					// An intermediary's 404 is not evidence that this RuntimeClass is missing.
					return fmt.Errorf("private reader detail: %w", apierrors.NewGenericServerResponse(http.StatusNotFound, "get", nodev1.Resource("runtimeclasses"), key.Name, "", 0, true))
				}
				return c.Get(ctx, key, object, opts...)
			}})
			reconcileWithUpstreamSimulation(t, &Reconciler{Client: c, Reader: reader, Scheme: scheme}, w)
			condition := meta.FindStatusCondition(getAgentInstance(t, c, w).Status.Conditions, "CapabilityValidated")
			if condition == nil || strings.Contains(condition.Message, "private reader detail") {
				t.Fatalf("invalid public condition: %+v", condition)
			}
			if missingPVC {
				if condition.Status != metav1.ConditionFalse || condition.Reason != "PVCNotFound" {
					t.Fatalf("lost confirmed problem: %+v", condition)
				}
				if err := c.Get(ctx, client.ObjectKeyFromObject(w), sandbox.Object()); !apierrors.IsNotFound(err) {
					t.Fatal("expected no allocation", err)
				}
			} else {
				if condition.Status != metav1.ConditionUnknown {
					t.Fatalf("inconclusive read changed admission: %+v", condition)
				}
				getSandbox(t, c, w)
			}
		})
	}
}
