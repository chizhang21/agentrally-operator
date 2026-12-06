package capabilities

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func ciliumDaemon(config string) *appsv1.DaemonSet {
	ds := daemon("cilium", "cilium-agent")
	ds.Spec.Template.Spec.Volumes = []corev1.Volume{{Name: "cilium-config", VolumeSource: corev1.VolumeSource{
		ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: config}},
	}}}
	ds.Spec.Template.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "cilium-config", MountPath: "/tmp/cilium/config-map"}}
	ds.Spec.Template.Spec.Containers[0].Args = []string{"--config-dir=/tmp/cilium/config-map"}
	return ds
}

func TestNetworkPolicyConfigurationUsesEffectiveArguments(t *testing.T) {
	for _, test := range []struct {
		name, container, want string
		command, args         []string
	}{
		{name: "kube-router", container: "kube-router", args: []string{"--run-firewall=true", "--run-firewall=false"}, want: "Unsupported"},
		{name: "kube-router", container: "kube-router", command: []string{"/usr/local/bin/kube-router", "--run-firewall=false"}, want: "Unsupported"},
		{name: "aws-node", container: "aws-eks-nodeagent", args: []string{"--enable-network-policy=true", "--enable-network-policy=false"}, want: "Unsupported"},
		{name: "cilium", container: "cilium-agent", args: []string{"--enable-policy", "never"}, want: "Unsupported"},
		{name: "cilium", container: "cilium-agent", args: []string{"--enable-k8s-networkpolicy=false", "--enable-k8s-networkpolicy=true"}, want: "Supported"},
		{name: "cilium", container: "cilium-agent", args: []string{"--enable-policy", "unrecognized"}, want: "Unknown"},
		{name: "kube-router", container: "kube-router", command: []string{"sh", "-c", "exec kube-router --run-firewall=false"}, want: "Unknown"},
	} {
		t.Run(test.name+test.container+test.want, func(t *testing.T) {
			ds := daemon(test.name, test.container)
			if test.name == "cilium" {
				ds = ciliumDaemon("cilium-config")
			}
			ds.Spec.Template.Spec.Containers[0].Command = test.command
			ds.Spec.Template.Spec.Containers[0].Args = append(ds.Spec.Template.Spec.Containers[0].Args, test.args...)
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cilium-config", Namespace: ds.Namespace}, Data: map[string]string{"enable-policy": "default"}}
			observed := observedProviders(t, t.Context(), testClient(t, ds, cm))
			if len(observed) != 1 || observed[0].Status != test.want {
				t.Fatalf("effective provider configuration: %+v", observed)
			}
		})
	}
}

func TestCiliumDoesNotAssumeHowMountedConfigurationIsLoaded(t *testing.T) {
	for _, scenario := range []string{"unused mount", "projected keys", "binary data", "extra config file", "unresolved config file", "shadowed policy file"} {
		t.Run(scenario, func(t *testing.T) {
			ds := ciliumDaemon("cilium-config")
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cilium-config", Namespace: ds.Namespace}, Data: map[string]string{"enable-policy": "default"}}
			switch scenario {
			case "unused mount":
				ds.Spec.Template.Spec.Containers[0].Args = nil
			case "projected keys":
				cm.Data = map[string]string{"custom": "never"}
				ds.Spec.Template.Spec.Volumes[0].ConfigMap.Items = []corev1.KeyToPath{{Key: "custom", Path: "enable-policy"}}
			case "binary data":
				cm.BinaryData = map[string][]byte{"enable-k8s-networkpolicy": []byte("false")}
			case "extra config file":
				ds.Spec.Template.Spec.Containers[0].Args = append(ds.Spec.Template.Spec.Containers[0].Args, "--config=/etc/cilium/config.yaml")
			case "unresolved config file":
				ds.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "CILIUM_CONFIG", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "other"}, Key: "path"}}}}
			case "shadowed policy file":
				ds.Spec.Template.Spec.Containers[0].VolumeMounts = append(ds.Spec.Template.Spec.Containers[0].VolumeMounts,
					corev1.VolumeMount{Name: "cilium-config", MountPath: "/tmp/cilium/config-map/policy-audit-mode", SubPath: "audit"})
			}
			observed := observedProviders(t, t.Context(), testClient(t, ds, cm))
			if observed.condition(1).Status != metav1.ConditionUnknown || len(observed) != 1 || observed[0].Status != "Unknown" {
				t.Fatal("unresolved effective configuration became positive evidence", observed)
			}
		})
	}
}

func TestNetworkRecognitionHandlesRenamedAndCoexistingProviders(t *testing.T) {
	renamed := ciliumDaemon("custom-cilium-config")
	renamed.Name = "renamed-agent"
	renamed.Spec.Template.Labels = map[string]string{"k8s-app": "cilium"}
	config := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "custom-cilium-config", Namespace: renamed.Namespace}, Data: map[string]string{"enable-policy": "default"}}
	for _, ds := range []*appsv1.DaemonSet{renamed, daemon("kube-network-policies", "kube-network-policies"), daemon("kube-flannel-ds", "kube-network-policies")} {
		t.Run(ds.Name, func(t *testing.T) {
			observed := observedProviders(t, t.Context(), testClient(t, ds, config))
			if observed.condition(1).Status != metav1.ConditionTrue || len(observed) != 1 {
				t.Fatalf("documented policy installation not recognized: %+v", observed)
			}
		})
	}
	observed := observedProviders(t, t.Context(), testClient(t, daemon("kindnet", "kindnet-cni")))
	if len(observed) != 1 || observed[0].Status != "Unknown" {
		t.Fatal("version-dependent kindnet implementation became an unconditional negative")
	}
	// A missing optional Cilium config must not erase another ready provider.
	observed = observedProviders(t, t.Context(), testClient(t, ciliumDaemon("missing"), daemon("calico-node", "calico-node")))
	if observed.condition(1).Status != metav1.ConditionTrue || len(observed) != 2 {
		t.Fatal("missing optional provider configuration hid a coexisting engine", observed)
	}
}
