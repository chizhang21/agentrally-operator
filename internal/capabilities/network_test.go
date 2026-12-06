package capabilities

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func testClient(t *testing.T, objects ...client.Object) client.WithWatch {
	t.Helper()
	return fake.NewClientBuilder().WithObjects(objects...).Build()
}

func observedProviders(t *testing.T, ctx context.Context, r client.Reader) providerObservations {
	t.Helper()
	observed, err := observeNetwork(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	return observed
}

func daemon(name, container string) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kube-system", Generation: 2}, Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: container}}}}}, Status: appsv1.DaemonSetStatus{ObservedGeneration: 2, DesiredNumberScheduled: 1, NumberReady: 1}}
}

func TestNetworkDiscoveryRequiresTrustedNamespace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted bool
	}{
		{"tenant", false}, {"administrator-approved", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := daemon("calico-node", "calico-node")
			ds.Namespace = tc.name
			ds.Spec.Template.Spec.Containers[0].Image = "busybox:1.36"
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ds.Namespace}}
			if tc.trusted {
				ns.Labels = map[string]string{"arally.io/network-discovery": "trusted"}
			}
			status := observedProviders(t, context.Background(), testClient(t, ds, ns))
			if (status.condition(1).Status == metav1.ConditionTrue) != tc.trusted {
				t.Fatalf("unexpected provider trust: %+v", status)
			}
		})
	}
}
