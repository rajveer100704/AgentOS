package operator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/saivedant169/AegisFlow/api/v1alpha1"
	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/config"
	"github.com/saivedant169/AegisFlow/internal/middleware"
)

// Invariant: a key keeps its principal, role and scope from the tenant resource to the
// running gateway, and gets no more access than was asked for.

func TestBuildConfigKeepsKeyIdentity(t *testing.T) {
	cfg := BuildConfig(GatewayInput{}, nil, nil, []TenantInput{{ID: "a", APIKeys: []string{"plain"}, Keys: []TenantKeyInput{
		{Key: "k1", Role: "viewer", Principal: "agent"},
		{KeyEnv: "E", Role: "admin", Principal: "root", Scope: "global"},
		{Key: "k3"},
	}}}, nil)
	want := []config.APIKeyEntry{
		{Key: "plain", Role: "operator"},
		{Key: "k1", Role: "viewer", Principal: "agent"},
		{KeyEnv: "E", Role: "admin", Principal: "root", Scope: "global"},
		{Key: "k3", Role: "operator"},
	}
	if got := cfg.Tenants[0].APIKeys; !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func key(env, role, principal, scope string) v1alpha1.TenantKeyRef {
	return v1alpha1.TenantKeyRef{SecretRef: v1alpha1.SecretRef{Name: "s", Key: env}, Role: role, Principal: principal, Scope: scope}
}

func reconcile(t *testing.T, keys ...v1alpha1.TenantKeyRef) (string, error) {
	t.Helper()
	tenant := &v1alpha1.AegisFlowTenant{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "ns"}, Spec: v1alpha1.TenantSpec{APIKeySecrets: keys}}
	cl := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(tenant.DeepCopyObject().(*v1alpha1.AegisFlowTenant)).Build()
	if err := NewReconciler(cl, "ns").Reconcile(context.Background()); err != nil {
		return "", err
	}
	var cm corev1.ConfigMap
	if err := cl.Get(context.Background(), keyFor("agentos-config", "ns"), &cm); err != nil {
		t.Fatal(err)
	}
	return cm.Data["agentos.yaml"], nil
}

func TestReconciledConfigAuthorizesAsDeclared(t *testing.T) {
	t.Setenv("AGENT_KEY", "agent-secret")
	t.Setenv("ROOT_KEY", "root-secret")
	t.Setenv("PLAIN_KEY", "plain-secret")
	text, err := reconcile(t, key("AGENT_KEY", "viewer", "agent", ""), key("ROOT_KEY", "admin", "root", "global"), key("PLAIN_KEY", "", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "-secret") {
		t.Fatal("the ConfigMap must not contain the keys")
	}
	path := filepath.Join(t.TempDir(), "agentos.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("the gateway cannot load the generated config: %v", err)
	}
	for secret, want := range map[string]authz.Caller{
		"agent-secret": {TenantID: "a", Role: "viewer", Principal: "agent"},
		"root-secret":  {TenantID: "a", Role: "admin", Principal: "root", Global: true},
		"plain-secret": {TenantID: "a", Role: "operator"},
	} {
		var got authz.Caller
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-API-Key", secret)
		middleware.Auth(cfg)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = middleware.CallerFromContext(r.Context())
		})).ServeHTTP(httptest.NewRecorder(), req)
		if got != want {
			t.Errorf("%s: got %+v, want %+v", secret, got, want)
		}
	}
}

func TestReconcileRefusesInvalidKeys(t *testing.T) {
	for name, bad := range map[string]v1alpha1.TenantKeyRef{
		"role": key("E", "root", "p", ""), "scope": key("E", "", "p", "all"), "no key": key("", "", "p", ""),
	} {
		if text, err := reconcile(t, bad); err == nil {
			t.Errorf("invalid %s was written: %s", name, text)
		}
	}
}
