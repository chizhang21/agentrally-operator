//go:build e2e

package e2e_test

import (
	"context"
	"testing"

	v1 "agentrally/operator/api/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func readyGroup(t *testing.T, ctx context.Context, kube client.Client, name string) *v1.AgentGroup {
	t.Helper()
	group := &v1.AgentGroup{ObjectMeta: metav1.ObjectMeta{Name: name}}
	create(t, ctx, kube, group)
	await(t, name+" Group readiness", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(group), group)
		return conditionTrue(group.Status.Conditions, "Ready", group.Generation), err
	})
	return group
}

func testAgent(group *v1.AgentGroup, name, command string) (*v1.AgentDefinition, *v1.AgentInstance) {
	definition := &v1.AgentDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: group.Status.Namespace}, Spec: v1.AgentDefinitionSpec{AgentGroupRef: v1.AgentGroupReference{Name: group.Name}, Template: "generic", Security: &v1.AgentSecurity{RunAsUser: ptr.To(int64(1000))}, Container: &v1.AgentContainerSpec{Image: "docker.io/library/busybox:1.37.0", Command: []string{"sh", "-ec"}, Args: []string{command}}}}

	return definition, &v1.AgentInstance{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: group.Status.Namespace}, Spec: v1.AgentInstanceSpec{
		AgentGroupRef: v1.AgentGroupReference{Name: group.Name}, DefinitionRef: v1.AgentDefinitionReference{Name: definition.Name},
	}}
}

func readyAgent(t *testing.T, ctx context.Context, kube client.Client, claim *v1.AgentInstance) {
	t.Helper()
	await(t, claim.Name+" Agent readiness", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(claim), claim)
		return conditionTrue(claim.Status.Conditions, "Ready", claim.Generation), err
	})
}
