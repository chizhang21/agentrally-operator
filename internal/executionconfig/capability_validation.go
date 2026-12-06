package executionconfig

import (
	"context"
	"strings"
	"time"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/controller"

	"github.com/chizhang21/kubecan/pkg/preflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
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
	problems, err := preflight.Validate(ctx, reader, namespace, *pod)
	for _, problem := range problems {
		reason := problem.Reason
		switch reason {
		case preflight.NodeSelectorConflict:
			reason = "RuntimeSchedulingConflict"
		case preflight.PVCLost, preflight.PVCTerminating:
			reason = "PVCUnavailable"
		}
		v.add(metav1.ConditionFalse, reason, problem.Field+": "+problem.Message)
	}
	if err != nil {
		v.add(metav1.ConditionUnknown, "ReferenceReadFailed", "A preflight reference could not be read")
	}
	if group.Spec.NetworkPolicy != nil {
		c := groupNetworkEvidence(group, time.Now())
		v.add(c.Status, c.Reason, c.Message)
	}
	return v.condition
}

// groupNetworkEvidence ignores stale configuration even if the Group controller is unavailable.
func groupNetworkEvidence(group *v1.AgentGroup, now time.Time) metav1.Condition {
	c := meta.FindStatusCondition(group.Status.Conditions, "NetworkPolicySupported")
	stamp := group.Status.NetworkPolicyObservedAt
	if c != nil && c.ObservedGeneration == group.Generation && stamp != nil && !now.Before(stamp.Time) && now.Sub(stamp.Time) <= 2*time.Minute {
		return *c
	}
	return metav1.Condition{Type: "NetworkPolicySupported", Status: metav1.ConditionUnknown, ObservedGeneration: group.Generation, Reason: "CapabilityEvidenceUnavailable", Message: "Current NetworkPolicy provider configuration is unavailable; traffic enforcement is not verified"}
}
