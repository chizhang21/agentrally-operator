package api_test

import (
	"reflect"
	"testing"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/testutil"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestAllManifestsSurviveAdmissionAndPruning(t *testing.T) {
	checks := map[string]func(*testing.T, *unstructured.Unstructured){}
	counts := map[string]int{}
	for _, plural := range []string{"agentgroups", "agentdefinitions", "agentinstances", "clustercapabilities", "clusterchecks"} {
		crd := renderedCRD(t, plural)
		schema := newAdmissionSchema(t, crd.Spec.Versions[0].Schema.OpenAPIV3Schema, true)
		checks[crd.Spec.Names.Kind] = func(t *testing.T, object *unstructured.Unstructured) {
			t.Helper()
			errors := apivalidation.ValidateObjectMetaAccessor(object, crd.Spec.Scope == apiextensionsv1.NamespaceScoped, apivalidation.NameIsDNSSubdomain, field.NewPath("metadata"))
			before := runtime.DeepCopyJSON(object.Object)
			pruning.Prune(object.Object, schema.structural, true)
			if !reflect.DeepEqual(before, object.Object) {
				t.Fatal("example contains unsupported fields lost at admission")
			}
			defaulting.Default(object.Object, schema.structural)
			errors = append(errors, schema.validate(object.Object, nil)...)
			if len(errors) != 0 {
				t.Fatalf("example fails CRD admission: %v", errors.ToAggregate())
			}
		}
	}
	for _, example := range testutil.ExampleManifests(t) {
		object := example.Object
		if object.GroupVersionKind().Group != v1.GroupVersion.Group {
			continue
		}
		t.Run(example.Path, func(t *testing.T) {
			check, known := checks[object.GetKind()]
			if !known || object.GetAPIVersion() != v1.GroupVersion.String() {
				t.Fatalf("example uses an unsupported AgentRally API: %s", object.GroupVersionKind())
			}
			check(t, object)
			counts[object.GetKind()]++
		})
	}
	for kind := range checks {
		if counts[kind] == 0 {
			t.Errorf("no %s examples were checked", kind)
		}
		t.Logf("validated %d %s examples", counts[kind], kind)
	}
}
