package packaging_test

import (
	"bytes"
	"testing"
)

// Installing Prometheus CRDs or retaining integration flags across an upgrade
// must not expose metrics without the top-level opt-in.
func TestMonitoringRequiresOptInEvenWhenPrometheusIsInstalled(t *testing.T) {
	apis := []string{"--api-versions", "monitoring.coreos.com/v1/ServiceMonitor",
		"--api-versions", "monitoring.coreos.com/v1/PrometheusRule"}
	for _, settings := range []string{"", "monitoring.enabled=false,monitoring.serviceMonitor=true,monitoring.prometheusRule=true"} {
		args := apis
		if settings != "" {
			args = append(args, "--set", settings)
		}
		objects := renderObjects(t, args...)
		if !bytes.Contains(objects["Deployment/agentrally-operator"], []byte("--metrics-bind-address=0")) {
			t.Fatal("metrics listener still enabled")
		}
		for _, key := range []string{"Service/agentrally-operator-metrics", "NetworkPolicy/agentrally-operator-metrics",
			"ServiceMonitor/agentrally-operator-metrics", "PrometheusRule/agentrally-operator-resources"} {
			if _, found := objects[key]; found {
				t.Fatalf("monitoring disabled but chart rendered %s", key)
			}
		}
	}
}
