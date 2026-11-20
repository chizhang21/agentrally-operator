package allocation

import (
	"context"
	"sort"

	v1 "agentrally/operator/api/v1alpha1"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (m *Manager) reconcileSpareBudget(ctx context.Context, group *v1.AgentGroup, pools []unstructured.Unstructured, definitions map[string]*v1.AgentDefinition) error {
	var managed, eligible []*unstructured.Unstructured
	targets := map[string]int64{}
	budget := int64(0)
	if policy := group.Spec.Prewarming; policy != nil {
		budget = int64(policy.Replicas)
		if policy.MaxTotalReplicas != nil {
			budget = min(budget, int64(*policy.MaxTotalReplicas))
		}
	}
	for i := range pools {
		pool := &pools[i]
		if !managedByGroup(pool, group) {
			continue
		}
		if pool.GetDeletionTimestamp() != nil {
			replicas, _, _ := unstructured.NestedInt64(pool.Object, "spec", "replicas")
			budget -= max(replicas, 0)
			continue
		}
		demand := poolDemand(pool, group, definitions)
		managed = append(managed, pool)
		targets[pool.GetName()] = demand
		if demand > 0 {
			eligible = append(eligible, pool)
		}
	}
	// Fill small requests first, then share the remaining budget. Equal
	// demands use stable names for remainder assignment; work is O(n log n).
	sort.Slice(eligible, func(i, j int) bool {
		a, b := eligible[i].GetName(), eligible[j].GetName()
		if targets[a] != targets[b] {
			return targets[a] < targets[b]
		}
		return a < b
	})
	budget = max(budget, 0)
	for i, pool := range eligible {
		left := int64(len(eligible) - i)
		share := budget / left
		if budget%left > 0 {
			share++
		}
		target := min(targets[pool.GetName()], share)
		targets[pool.GetName()] = target
		budget -= target
	}
	// Reductions precede increases. Optimistic locking also rejects inventories
	// invalidated by an in-flight allocation or reactivated Definition selection.
	for _, reducing := range []bool{true, false} {
		for _, pool := range managed {
			current, _, _ := unstructured.NestedInt64(pool.Object, "spec", "replicas")
			target := targets[pool.GetName()]
			if target == current || (target < current) != reducing {
				continue
			}
			base := pool.DeepCopy()
			if err := unstructured.SetNestedField(pool.Object, target, "spec", "replicas"); err != nil {
				return err
			}
			if err := m.Client.Patch(ctx, pool, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
				return err
			}
		}
	}
	return nil
}
