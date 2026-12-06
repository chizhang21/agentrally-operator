package capabilities

import (
	_ "embed"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

//go:embed catalog/network.yaml
var networkCatalog []byte

type networkDefinition struct {
	Provider               string            `json:"provider"`
	DaemonSets             []string          `json:"daemonSets"`
	Containers             []string          `json:"containers"`
	Labels                 map[string]string `json:"labels"`
	Status                 string            `json:"status"`
	MissingContainerStatus string            `json:"missingContainerStatus"`
	BooleanOption          string            `json:"booleanOption"`
	DefaultBooleanValue    *bool             `json:"defaultBooleanValue"`
}
type recognitionCatalog struct {
	Network       []networkDefinition `json:"network"`
	networkByName map[string]networkDefinition
}

var builtins = mustLoadCatalog()

func mustLoadCatalog() recognitionCatalog {
	var catalog recognitionCatalog
	if err := yaml.UnmarshalStrict(networkCatalog, &catalog); err != nil {
		panic(err)
	}
	if err := catalog.validate(); err != nil {
		panic(err)
	}
	return catalog
}

func (c *recognitionCatalog) validate() error {
	c.networkByName = map[string]networkDefinition{}
	for _, r := range c.Network {
		validStatuses := oneOf(r.Status, "", "Unknown", "Unsupported") && oneOf(r.MissingContainerStatus, "", "Unknown", "Unsupported")
		if r.Provider == "" || len(r.DaemonSets) == 0 || !validStatuses || r.DefaultBooleanValue != nil && r.BooleanOption == "" {
			return fmt.Errorf("invalid network signature %+v", r)
		}
		for _, name := range r.DaemonSets {
			if name == "" {
				return fmt.Errorf("empty network matcher")
			}
			if _, exists := c.networkByName[name]; exists {
				return fmt.Errorf("duplicate network signature %q", name)
			}
			c.networkByName[name] = r
		}
	}
	return nil
}

func oneOf(value string, choices ...string) bool {
	for _, choice := range choices {
		if value == choice {
			return true
		}
	}
	return false
}

func networkRule(ds *appsv1.DaemonSet) (networkDefinition, bool) {
	if rule, found := builtins.networkByName[ds.Name]; found {
		return rule, true
	}
	for _, rule := range builtins.Network {
		if len(rule.Labels) == 0 {
			continue
		}
		matches := func(labels map[string]string) bool {
			for key, value := range rule.Labels {
				if observed, exists := labels[key]; !exists || observed != value {
					return false
				}
			}
			return true
		}
		if matches(ds.Labels) || matches(ds.Spec.Template.Labels) {
			for _, container := range ds.Spec.Template.Spec.Containers {
				if oneOf(container.Name, rule.Containers...) {
					return rule, true
				}
			}
		}
	}
	return networkDefinition{}, false
}
