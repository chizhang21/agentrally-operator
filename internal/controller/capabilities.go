package controller

import (
	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/capabilities"

	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// CapabilityChanges wakes policy Groups when usable network evidence changes.
// Periodic reconciliation still checks freshness and recovers missed events.
func CapabilityChanges() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(update event.UpdateEvent) bool {
		before, beforeOK := update.ObjectOld.(*v1.ClusterCapabilities)
		after, afterOK := update.ObjectNew.(*v1.ClusterCapabilities)
		if !beforeOK || !afterOK {
			return true
		}
		return capabilities.NetworkCondition(before, 0).Status != capabilities.NetworkCondition(after, 0).Status
	}}
}
