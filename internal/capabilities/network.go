package capabilities

import (
	"context"
	"fmt"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A negative result for one provider cannot rule out other policy engines.
type providerObservation struct{ Name, Namespace, Provider, Status, Reason string }
type providerObservations []providerObservation

// NetworkCondition reports provider configuration, not evidence of traffic enforcement.
func NetworkCondition(ctx context.Context, reader client.Reader, generation int64) metav1.Condition {
	providers, err := observeNetwork(ctx, reader)
	c := providers.condition(generation)
	if err != nil {
		c.Reason = "CapabilityEvidenceUnavailable"
		c.Message = "Could not read NetworkPolicy provider configuration; traffic enforcement is not verified"
	}
	return c
}

func (providers providerObservations) condition(generation int64) metav1.Condition {
	c := metav1.Condition{Type: "NetworkPolicySupported", ObservedGeneration: generation, Status: metav1.ConditionUnknown, Reason: "NetworkPolicyProviderNotRecognized", Message: "No configured NetworkPolicy provider confirmed; traffic enforcement is not verified"}
	for _, p := range providers {
		if p.Status == "Supported" {
			c.Status, c.Reason = metav1.ConditionTrue, "ProviderConfigurationObserved"
			c.Message = fmt.Sprintf("Observed %s configuration on DaemonSet %s/%s; traffic enforcement is not verified", p.Provider, p.Namespace, p.Name)
			return c
		}
		c.Reason = "NoConfiguredPolicyEngineObserved"
	}
	return c
}

func networkProvider(ctx context.Context, reader client.Reader, ds appsv1.DaemonSet) (providerObservation, bool, error) {
	rule, recognized := networkRule(&ds)
	p := providerObservation{Name: ds.Name, Namespace: ds.Namespace, Provider: rule.Provider, Status: "Unknown"}
	if !recognized {
		return p, false, nil
	}
	trusted, err := trustedNetworkNamespace(ctx, reader, ds.Namespace)
	if err != nil || !trusted {
		return p, false, err
	}
	var containers []corev1.Container
	for _, c := range ds.Spec.Template.Spec.Containers {
		if len(rule.Containers) == 0 || oneOf(c.Name, rule.Containers...) {
			containers = append(containers, c)
		}
	}
	if len(rule.Containers) > 0 && len(containers) == 0 {
		if rule.MissingContainerStatus == "" {
			return p, false, nil
		}
		p.Status, p.Reason = rule.MissingContainerStatus, "NetworkPolicyControllerNotObserved"
	} else {
		p.Status, p.Reason, err = networkConfiguration(ctx, reader, &ds, rule, containers)
		if err != nil {
			return p, true, err
		}
	}
	if ds.DeletionTimestamp != nil || ds.Status.ObservedGeneration != ds.Generation || ds.Status.DesiredNumberScheduled < 1 || ds.Status.NumberReady < ds.Status.DesiredNumberScheduled {
		p.Status, p.Reason = "Unknown", "NetworkPolicyProviderNotReady"
	}
	return p, true, nil
}

// System installation namespaces and explicitly approved custom namespaces are
// administrator-controlled. Names in ordinary tenant namespaces are not evidence.
func trustedNetworkNamespace(ctx context.Context, reader client.Reader, name string) (bool, error) {
	if oneOf(name, "kube-system", "calico-system", "kube-flannel") {
		return true, nil
	}
	namespace := &corev1.Namespace{}
	if err := reader.Get(ctx, types.NamespacedName{Name: name}, namespace); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return namespace.DeletionTimestamp == nil && namespace.Labels["arally.io/network-discovery"] == "trusted", nil
}

func observeNetwork(ctx context.Context, reader client.Reader) (providerObservations, error) {
	daemons := &appsv1.DaemonSetList{}
	if err := reader.List(ctx, daemons); err != nil {
		return nil, err
	}
	sort.Slice(daemons.Items, func(i, j int) bool {
		a, b := daemons.Items[i], daemons.Items[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	var providers []providerObservation
	for _, ds := range daemons.Items {
		p, recognized, err := networkProvider(ctx, reader, ds)
		if err != nil {
			return nil, err
		}
		if recognized {
			providers = append(providers, p)
		}
	}
	return providers, nil
}
