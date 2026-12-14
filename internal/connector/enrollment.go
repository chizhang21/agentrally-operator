package connector

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Only called by the elected replica. Inspect the authoritative Secret, not its
// eventually consistent volume projection, before spending an invitation.
func (c *Client) ensureRuntimeToken(ctx context.Context) error {
	cfg := c.config
	secrets := c.executor.Client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(cfg.Namespace)
	secret, err := secrets.Get(ctx, cfg.RuntimeSecret, metav1.GetOptions{})
	if err != nil {
		return errors.New("cannot read runtime Secret")
	}
	existing, _, err := unstructured.NestedString(secret.Object, "data", "token")
	if err != nil {
		return errors.New("invalid runtime Secret")
	}
	// Revocation/401 must not cause an automatic re-enrollment.
	if existing != "" {
		return nil
	}
	bootstrap, err := loadToken(cfg.EnrollmentFile)
	if err != nil {
		return errors.New("no runtime token or usable enrollment token")
	}
	endpoint := strings.TrimSuffix(c.requests, "/requests") + "/enroll"
	resp, err := c.sendBearer(ctx, http.MethodPost, endpoint, nil, bootstrap)
	if err != nil {
		return errors.New("enrollment transport failed; check registration before reissuing")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return errors.New("enrollment rejected or unavailable; check registration and token expiry")
	}
	var result struct {
		Token string `json:"token"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &result) != nil {
		return errors.New("invalid enrollment response")
	}
	if _, err := validateToken(result.Token); err != nil || result.Token == bootstrap {
		return errors.New("invalid runtime token")
	}
	if err := unstructured.SetNestedField(secret.Object, base64.StdEncoding.EncodeToString([]byte(result.Token)), "data", "token"); err != nil {
		return errors.New("invalid runtime Secret data")
	}
	// Update uses the resourceVersion of the initially empty Secret.
	if _, err = secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		return errors.New("runtime token persistence unconfirmed; inspect registration before reissuing")
	}
	return nil
}
