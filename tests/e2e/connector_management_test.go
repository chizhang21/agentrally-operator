//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "agentrally/operator/api/v1alpha1"
	"agentrally/operator/internal/connector"
	"agentrally/operator/internal/testutil"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// Management requests use the dedicated Connector identity against the Kind API.
func TestConnectorManagement(t *testing.T) {
	admin, _ := e2eClient(t)
	if err := rbacv1.AddToScheme(admin.Scheme()); err != nil {
		t.Fatal(err)
	}
	adminConfig, _ := testutil.E2EConfig(t, "", "")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	objects := testutil.RenderChart(t, "../../chart",
		"--set", "connector.enabled=true",
		"--set", "connector.endpoint=https://backend.example/",
		"--set", "connector.id=cluster-one",
		"--set", "connector.credentialsSecret=backend-credentials",
	)
	for _, object := range []client.Object{&rbacv1.ClusterRole{}, &rbacv1.ClusterRoleBinding{}, &corev1.ServiceAccount{}} {
		name := "ClusterRole/agentrally-operator-agentrally-system-connector"
		if _, ok := object.(*rbacv1.ClusterRoleBinding); ok {
			name = "ClusterRoleBinding/agentrally-operator-agentrally-system-connector"
		}
		if _, ok := object.(*corev1.ServiceAccount); ok {
			name = "ServiceAccount/agentrally-operator-connector"
		}
		if err := yaml.Unmarshal(objects[name], object); err != nil {
			t.Fatal(err)
		}
		if err := admin.Create(ctx, object); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := client.IgnoreNotFound(admin.Delete(context.Background(), object)); err != nil {
				t.Error(err)
			}
		})
	}
	config := rest.CopyConfig(adminConfig)
	config.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:agentrally-system:agentrally-operator-connector",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:agentrally-system", "system:authenticated"}}
	var secretDeletes, configMapDeletes atomic.Int32
	config.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return managementRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/secrets/") {
				secretDeletes.Add(1)
			}
			if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/configmaps/") {
				configMapDeletes.Add(1)
			}
			return next.RoundTrip(r)
		})
	})
	kube, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := connector.NewMetadataClient(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 5*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := kube.Resource(v1.GroupVersion.WithResource("agentgroups")).Get(ctx, "connector-team", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	}); err != nil {
		t.Fatal("rendered Connector RBAC did not become available:", err)
	}
	identityClient, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, access := range []authorizationv1.ResourceAttributes{
		{Group: "arally.io", Resource: "agentinstances", Subresource: "status", Verb: "update", Namespace: "agentrally-connector-team"},
		{Resource: "pods", Verb: "create", Namespace: "agentrally-connector-team"},
		{Resource: "secrets", Verb: "update", Namespace: "agentrally-connector-team"},
		{Resource: "nodes", Verb: "list"},
		{Group: "networking.k8s.io", Resource: "networkpolicies", Verb: "update", Namespace: "agentrally-connector-team"},
		{Group: "discovery.k8s.io", Resource: "endpointslices", Verb: "list", Namespace: "agentrally-connector-team"},
	} {
		review, err := identityClient.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &access}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if review.Status.Allowed {
			t.Fatalf("Connector inherited controller privileges: %+v", access)
		}
	}
	commands := make(chan connector.Request)
	responses := make(chan connector.Response, 1)
	var ackAttempts, deleteACKAttempts, configMapACKAttempts, configMapDeleteACKAttempts atomic.Int32
	var responseMu sync.Mutex
	firstResponses := map[string][]byte{}
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-management-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /internal/connectors/test-cluster/requests":
			select {
			case request := <-commands:
				_ = json.NewEncoder(w).Encode(request)
			case <-r.Context().Done():
			}
		case "POST /internal/connectors/test-cluster/responses":
			data, err := io.ReadAll(io.LimitReader(r.Body, connector.MaxMessageBytes+1))
			var response connector.Response
			if err != nil || json.Unmarshal(data, &response) != nil {
				t.Error("invalid management response")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var attempts *atomic.Int32
			switch response.ID {
			case "create-secret":
				attempts = &ackAttempts
			case "delete-secret":
				attempts = &deleteACKAttempts
			case "create-configmap":
				attempts = &configMapACKAttempts
			case "delete-configmap":
				attempts = &configMapDeleteACKAttempts
			}
			if attempts != nil {
				responseMu.Lock()
				if attempts.Add(1) == 1 {
					firstResponses[response.ID] = append([]byte(nil), data...)
					responseMu.Unlock()
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if !bytes.Equal(firstResponses[response.ID], data) {
					t.Error("response retry changed the executed write result")
				}
				responseMu.Unlock()
			}
			select {
			case responses <- response:
			case <-ctx.Done():
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer backend.Close()
	directory := t.TempDir()
	token, ca := filepath.Join(directory, "token"), filepath.Join(directory, "ca.crt")
	if err := os.WriteFile(token, []byte("local-management-test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: backend.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	relay, err := connector.NewClient(connector.Config{Endpoint: backend.URL, ID: "test-cluster", TokenFile: token, CAFile: ca}, connector.Executor{Client: kube, Metadata: metadata})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- relay.Start(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("management relay did not stop")
		}
	}()
	send := func(request connector.Request, want int) connector.Response {
		t.Helper()
		select {
		case commands <- request:
		case <-ctx.Done():
			t.Fatal("management delivery timed out")
		}
		select {
		case response := <-responses:
			if response.ID != request.ID || response.Status != want {
				t.Fatalf("%s: status=%d, want=%d: %s", request.ID, response.Status, want, response.Body)
			}
			return response
		case <-ctx.Done():
			t.Fatal("management result timed out")
			return connector.Response{}
		}
	}
	groupRequest := connector.Request{ID: "create-group", Method: http.MethodPost, Resource: "agentgroups", Scope: &connector.RequestScope{GroupName: "connector-team"},
		Body: json.RawMessage(`{"apiVersion":"arally.io/v1alpha1","kind":"AgentGroup","metadata":{"name":"connector-team"},"spec":{"allocationPaused":true}}`)}
	createdGroup := send(groupRequest, http.StatusCreated)
	group := &v1.AgentGroup{}
	if err := json.Unmarshal(createdGroup.Body, group); err != nil || group.UID == "" {
		t.Fatal("Group creation did not return its native identity")
	}
	t.Cleanup(func() {
		if err := client.IgnoreNotFound(admin.Delete(context.Background(), group)); err != nil {
			t.Error(err)
		}
	})
	await(t, "Connector Group namespace ready", func() (bool, error) {
		err := admin.Get(ctx, client.ObjectKeyFromObject(group), group)
		return group.Status.Namespace != "" && conditionTrue(group.Status.Conditions, "Ready", group.Generation), err
	})
	inventory := send(connector.Request{ID: "group-inventory", Method: http.MethodGet, Resource: "agentgroups", Limit: 500}, http.StatusOK)
	if strings.Contains(string(inventory.Body), `"spec"`) || !strings.Contains(string(inventory.Body), string(group.UID)) {
		t.Fatal("Group inventory exposed configuration instead of identities")
	}
	scope := &connector.RequestScope{GroupName: group.Name, GroupUID: string(group.UID)}
	identity := send(connector.Request{ID: "namespace", Method: http.MethodGet, Resource: "namespaces", Scope: scope}, http.StatusOK)
	var namespace metav1.PartialObjectMetadata
	if json.Unmarshal(identity.Body, &namespace) != nil || namespace.UID == "" {
		t.Fatal("namespace identity discovery failed")
	}
	scope.NamespaceUID = string(namespace.UID)
	secretRequest := connector.Request{ID: "create-secret", Method: http.MethodPost, Resource: "secrets", Namespace: namespace.Name, Scope: scope,
		Body: json.RawMessage(`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"credentials","namespace":"` + namespace.Name + `"},"stringData":{"key":"sensitive-management-marker"}}`)}
	secretResponse := send(secretRequest, http.StatusCreated)
	if ackAttempts.Load() != 2 || strings.Contains(string(secretResponse.Body), "sensitive-management-marker") || strings.Contains(string(secretResponse.Body), `"keys"`) || strings.Contains(string(secretResponse.Body), `"stringData"`) || strings.Contains(string(secretResponse.Body), `"type"`) {
		t.Fatal("Secret ACK retry replayed a write or leaked content")
	}
	var secretIdentity metav1.PartialObjectMetadata
	if json.Unmarshal(secretResponse.Body, &secretIdentity) != nil || secretIdentity.Kind != "PartialObjectMetadata" || secretIdentity.APIVersion != "meta.k8s.io/v1" || len(secretIdentity.Annotations) != 1 || secretIdentity.Annotations["arally.io/connector-operation-id"] != secretRequest.ID {
		t.Fatal("Secret result cannot be correlated")
	}
	duplicateSecret := secretRequest
	duplicateSecret.ID = "duplicate-secret"
	send(duplicateSecret, http.StatusConflict)
	for _, name := range []string{"credentials", ""} {
		response := send(connector.Request{ID: "secret-read-" + name, Method: http.MethodGet, Resource: "secrets", Namespace: namespace.Name, Name: name, Scope: scope, Limit: 0}, http.StatusOK)
		if strings.Contains(string(response.Body), "sensitive-management-marker") || strings.Contains(string(response.Body), `"data"`) || strings.Contains(string(response.Body), `"type"`) {
			t.Fatal("Secret discovery returned content fields")
		}
	}
	verifyRegistrySecrets(t, namespace.Name, scope, send)
	verifyConfigMapCreation(t, secretRequest, send)
	if configMapACKAttempts.Load() != 2 {
		t.Fatal("ConfigMap creation ACK failure did not retry the same result")
	}
	definitionRequest := connector.Request{ID: "create-definition", Method: http.MethodPost, Resource: "agentdefinitions", Namespace: namespace.Name, Scope: scope,
		Body: json.RawMessage(`{"apiVersion":"arally.io/v1alpha1","kind":"AgentDefinition","metadata":{"name":"agent","namespace":"` + namespace.Name + `"},"spec":{"agentGroupRef":{"name":"connector-team"},"template":"generic","container":{"image":"example/agent","env":[{"name":"API_KEY","valueFrom":{"secretKeyRef":{"name":"credentials","key":"key"}}},{"name":"MODE","valueFrom":{"configMapKeyRef":{"name":"settings","key":"mode"}}}]}}}`)}
	definitionResponse := send(definitionRequest, http.StatusCreated)
	definitionObject := &v1.AgentDefinition{}
	if json.Unmarshal(definitionResponse.Body, definitionObject) != nil || definitionObject.Spec.Container == nil || len(definitionObject.Spec.Container.Env) != 2 || definitionObject.Spec.Container.Env[0].ValueFrom == nil || definitionObject.Spec.Container.Env[0].ValueFrom.SecretKeyRef == nil || definitionObject.Spec.Container.Env[0].ValueFrom.SecretKeyRef.Name != "credentials" || definitionObject.Spec.Container.Env[1].ValueFrom == nil || definitionObject.Spec.Container.Env[1].ValueFrom.ConfigMapKeyRef == nil || definitionObject.Spec.Container.Env[1].ValueFrom.ConfigMapKeyRef.Name != "settings" {
		t.Fatal("definition creation changed native credential references")
	}
	unknownField := definitionRequest
	var invalidDefinition unstructured.Unstructured
	if err := json.Unmarshal(definitionRequest.Body, &invalidDefinition); err != nil {
		t.Fatal(err)
	}
	invalidDefinition.SetName("invalid-definition")
	if err := unstructured.SetNestedField(invalidDefinition.Object, true, "spec", "unexpectedField"); err != nil {
		t.Fatal(err)
	}
	unknownField.ID = "unknown-native-field"
	unknownField.Body, err = json.Marshal(&invalidDefinition)
	if err != nil {
		t.Fatal(err)
	}
	send(unknownField, http.StatusBadRequest)
	instanceRequest := connector.Request{ID: "create-instance", Method: http.MethodPost, Resource: "agentinstances", Namespace: namespace.Name, Scope: scope,
		Body: json.RawMessage(`{"apiVersion":"arally.io/v1alpha1","kind":"AgentInstance","metadata":{"name":"agent","namespace":"` + namespace.Name + `"},"spec":{"agentGroupRef":{"name":"connector-team"},"definitionRef":{"name":"agent"},"workspace":{"mountPath":"/workspace","volumeClaimTemplate":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}}}}},"status":{"sandboxName":"forged"}}`)}
	instanceResponse := send(instanceRequest, http.StatusCreated)
	instance := &v1.AgentInstance{}
	if json.Unmarshal(instanceResponse.Body, instance) != nil || instance.UID == "" || instance.Status.SandboxName != "" || instance.Spec.Workspace == nil {
		t.Fatal("instance lost identity or workspace configuration, or accepted controller status")
	}
	invalid := instanceRequest
	wrongScope := *scope
	wrongScope.NamespaceUID = "different-namespace"
	invalid.ID, invalid.Scope = "stale-namespace", &wrongScope
	send(invalid, http.StatusForbidden)
	// Native PVCs are observed under the namespace scope, never created by the Operator.
	foreignNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "agentrally-connector-foreign-storage"}}
	if err := admin.Create(ctx, foreignNamespace); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.IgnoreNotFound(admin.Delete(context.Background(), foreignNamespace)); err != nil {
			t.Error(err)
		}
	})
	for _, fixture := range []struct{ name, namespace string }{
		{"first", namespace.Name}, {"second", namespace.Name}, {"foreign-storage", foreignNamespace.Name},
	} {
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: fixture.name, Namespace: fixture.namespace,
			Annotations: map[string]string{"private": "sensitive-storage-marker"}},
			Spec: *instance.Spec.Workspace.VolumeClaimTemplate.DeepCopy()}
		if err := admin.Create(ctx, pvc); err != nil {
			t.Fatal(err)
		}
	}
	query := connector.Request{ID: "pvcs", Method: http.MethodGet, Resource: "persistentvolumeclaims", Namespace: namespace.Name, Scope: scope, Limit: 1}
	seen := map[string]bool{}
	for page := 0; ; page++ {
		if page > 5 {
			t.Fatal("PVC pagination did not terminate")
		}
		query.ID = fmt.Sprintf("pvcs-%d", page)
		response := send(query, http.StatusOK)
		var list unstructured.UnstructuredList
		if json.Unmarshal(response.Body, &list) != nil || len(list.Items) > 1 || strings.Contains(string(response.Body), "remainingItemCount") || strings.Contains(string(response.Body), "foreign-storage") || strings.Contains(string(response.Body), "sensitive-storage-marker") {
			t.Fatalf("PVC page escaped scope or exposed private fields: %s", response.Body)
		}
		for _, item := range list.Items {
			if seen[item.GetName()] {
				t.Fatal("PVC pagination repeated a record")
			}
			seen[item.GetName()] = true
		}
		query.Continue = list.GetContinue()
		if query.Continue == "" {
			break
		}
	}
	if len(seen) != 2 || !seen["first"] || !seen["second"] {
		t.Fatal("PVC pagination omitted records", seen)
	}
	if err := admin.Get(ctx, client.ObjectKeyFromObject(instance), instance); err != nil {
		t.Fatal(err)
	}
	read := connector.Request{ID: "instance-read", Method: http.MethodGet, Resource: "agentinstances", Name: instance.Name, Namespace: namespace.Name, Scope: scope}
	current := send(read, http.StatusOK)
	object := &unstructured.Unstructured{}
	if json.Unmarshal(current.Body, object) != nil {
		t.Fatal("cannot read created instance")
	}
	if err := unstructured.SetNestedField(object.Object, "Suspended", "spec", "operatingMode"); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(object)
	update := read
	update.ID, update.Method, update.Body = "suspend", http.MethodPut, body
	send(update, http.StatusOK)
	update.ID = "stale-update"
	send(update, http.StatusConflict)
	read.ID = "updated-instance"
	current = send(read, http.StatusOK)
	if json.Unmarshal(current.Body, object) != nil {
		t.Fatal("cannot read updated instance")
	}
	uid, rv := object.GetUID(), object.GetResourceVersion()
	options, _ := json.Marshal(metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv}})
	deletion := read
	deletion.ID, deletion.Method, deletion.Body = "delete-instance", http.MethodDelete, options
	send(deletion, http.StatusAccepted)
	verifyConfigMapDeletion(t, ctx, admin, config, secretRequest, send)
	if configMapDeleteACKAttempts.Load() != 2 || configMapDeletes.Load() != 3 {
		t.Fatalf("ConfigMap deletion replayed or bypassed guards: ACKs=%d, deletes=%d", configMapDeleteACKAttempts.Load(), configMapDeletes.Load())
	}
	verifySecretDeletion(t, ctx, admin, config, secretRequest, send)
	if deleteACKAttempts.Load() != 2 || secretDeletes.Load() != 3 {
		t.Fatalf("Secret deletion replayed or a rejected request reached Kubernetes: ACKs=%d, deletes=%d", deleteACKAttempts.Load(), secretDeletes.Load())
	}
	verifyGroupDeletion(t, ctx, admin, send)
}

func verifyGroupDeletion(t *testing.T, ctx context.Context, kube client.Client, send func(connector.Request, int) connector.Response) {
	t.Helper()
	group := readyGroup(t, ctx, kube, "deletion-guard")
	ns := &corev1.Namespace{}
	if err := kube.Get(ctx, client.ObjectKey{Name: group.Status.Namespace}, ns); err != nil {
		t.Fatal(err)
	}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "retained", Namespace: ns.Name}, Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("16Mi")}}}}
	create(t, ctx, kube, pvc)
	await(t, "Group observed retained PVC", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(group), group)
		return group.Status.Summary != nil && group.Status.Summary.Storage.PVCs == 1, err
	})
	fg := metav1.DeletePropagationForeground
	if err := kube.Delete(ctx, group, client.PropagationPolicy(fg)); (!apierrors.IsInvalid(err) && !apierrors.IsForbidden(err)) || !strings.Contains(err.Error(), "group-deletion.arally.io") {
		t.Fatalf("foreground Kubernetes delete was not denied: %v", err)
	}
	deleteGroup := func(id string, policy *metav1.DeletionPropagation, want int) {
		t.Helper()
		if err := kube.Get(ctx, client.ObjectKeyFromObject(group), group); err != nil || group.DeletionTimestamp != nil {
			t.Fatal("Group is not live", err)
		}
		body, err := json.Marshal(metav1.DeleteOptions{PropagationPolicy: policy, Preconditions: &metav1.Preconditions{UID: &group.UID, ResourceVersion: &group.ResourceVersion}})
		if err != nil {
			t.Fatal(err)
		}
		send(connector.Request{ID: id, Method: http.MethodDelete, Resource: "agentgroups", Name: group.Name, Scope: &connector.RequestScope{GroupName: group.Name, GroupUID: string(group.UID)}, Body: body}, want)
	}
	deleteGroup("reject-foreground", &fg, http.StatusBadRequest)
	deleteGroup("guarded-delete", nil, http.StatusAccepted)
	await(t, "GroupInUse while PVC remains", func() (bool, error) {
		err := kube.Get(ctx, client.ObjectKeyFromObject(group), group)
		cond := meta.FindStatusCondition(group.Status.Conditions, "Ready")
		return group.DeletionTimestamp != nil && cond != nil && cond.Reason == "GroupInUse", err
	})
	for _, obj := range []client.Object{ns, pvc} {
		uid := obj.GetUID()
		if err := kube.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil || obj.GetUID() != uid || obj.GetDeletionTimestamp() != nil {
			t.Fatalf("guard failed to preserve %T %s: %v", obj, obj.GetName(), err)
		}
	}
	if err := kube.Delete(ctx, pvc); err != nil {
		t.Fatal(err)
	}
	awaitDeleted(t, ctx, kube, group)
	awaitDeleted(t, ctx, kube, ns)
}
