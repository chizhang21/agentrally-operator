package connector

import (
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestEnrollmentPersistsRuntimeTokenBeforeLeaderReplacement(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	cfg.RuntimeSecret = "installation-runtime"
	cfg.Namespace = "installation"
	cfg.EnrollmentFile = cfg.TokenFile
	// A fresh installation has no runtime token projection yet.
	cfg.TokenFile = filepath.Join(t.TempDir(), "token")
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": cfg.RuntimeSecret, "namespace": cfg.Namespace}}}
	kube := fakeKube(obj)
	start := func() *Client {
		c, err := NewClient(cfg, Executor{Client: kube})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	leader := start()
	token := "arconn_" + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))
	leader.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/cluster-one/enroll") || r.Header.Get("Authorization") != "Bearer credential-one" {
			t.Fatal("invalid registration request")
		}
		return remoteResponse(r, 201, `{"token":"`+token+`"}`), nil
	})
	if err := leader.ensureRuntimeToken(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := kube.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(cfg.Namespace).Get(ctx, cfg.RuntimeSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stored, _, _ := unstructured.NestedString(got.Object, "data", "token")
	if stored != base64.StdEncoding.EncodeToString([]byte(token)) {
		t.Fatal("missing persisted credential")
	}
	if err := os.Remove(cfg.EnrollmentFile); err != nil {
		t.Fatal(err)
	}
	next := start()
	next.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("leader tried to enroll twice"); return nil, nil })
	if err := next.ensureRuntimeToken(ctx); err != nil {
		t.Fatal(err)
	}
}
