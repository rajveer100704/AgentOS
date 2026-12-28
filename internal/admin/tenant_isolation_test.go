package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/analytics"
	"github.com/saivedant169/AegisFlow/internal/approval"
	"github.com/saivedant169/AegisFlow/internal/audit"
	"github.com/saivedant169/AegisFlow/internal/budget"
	"github.com/saivedant169/AegisFlow/internal/config"
	"github.com/saivedant169/AegisFlow/internal/costopt"
	"github.com/saivedant169/AegisFlow/internal/envelope"
	"github.com/saivedant169/AegisFlow/internal/evidence"
	"github.com/saivedant169/AegisFlow/internal/provider"
	"github.com/saivedant169/AegisFlow/internal/telemetry"
	"github.com/saivedant169/AegisFlow/internal/toolpolicy"
	"github.com/saivedant169/AegisFlow/internal/usage"
	"github.com/saivedant169/AegisFlow/pkg/types"
)

// Invariants: the admin API shows tenant data only to an authenticated caller of that
// tenant or with global scope, on every endpoint; and a decision is recorded under the
// name of the authenticated reviewer.
//
// The tests use the real queue, ledger and audit log behind the real router. All data
// of a tenant contains "secret-of-<tenant>", so a leak shows up in any response.

type world struct {
	t      *testing.T
	router http.Handler
	server *Server
	queue  *approval.Queue
	audit  *audit.Logger
	ids    map[string]string // pending approval of each tenant
}

func newWorld(t *testing.T) *world {
	t.Helper()
	cfg := &config.Config{}
	cfg.Admin.GraphQL.Enabled = true
	for _, tenant := range []string{"red", "blue"} {
		cfg.Tenants = append(cfg.Tenants, config.TenantConfig{ID: tenant, Name: "secret-of-" + tenant, APIKeys: []config.APIKeyEntry{
			{Key: tenant + "-admin", Role: "admin", Principal: tenant + "-ann"},
			{Key: tenant + "-operator", Role: "operator", Principal: tenant + "-oli"},
			{Key: tenant + "-viewer", Role: "viewer", Principal: tenant + "-agent"},
			{Key: tenant + "-unnamed", Role: "admin"},
		}})
	}
	cfg.Tenants[0].APIKeys = append(cfg.Tenants[0].APIKeys,
		config.APIKeyEntry{Key: "global", Role: "admin", Principal: "gwen", Scope: config.ScopeGlobal},
		config.APIKeyEntry{Key: "global-viewer", Role: "viewer", Principal: "gus", Scope: config.ScopeGlobal})

	w := &world{t: t, queue: approval.NewQueue(10), ids: map[string]string{}}
	var err error
	if w.audit, err = audit.NewLogger(audit.NewMemoryStore()); err != nil {
		t.Fatal(err)
	}
	ledger, err := evidence.NewLedger("main", []string{"red", "blue"}, evidence.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	tracker := usage.NewTracker(usage.NewStore())
	log := NewRequestLog(10)
	collector := analytics.NewCollector(60)
	var scopes []budget.SpendScope
	var snapshots []costopt.UsageSnapshot
	for _, tenant := range []string{"red", "blue"} {
		secret := "secret-of-" + tenant
		env := envelope.NewEnvelope(envelope.ActorInfo{Type: "agent", ID: tenant + "-agent", SessionID: "s", TenantID: tenant},
			"task", envelope.ProtocolMCP, "tool", "target", envelope.CapWrite)
		env.PolicyDecision = envelope.DecisionReview
		env.Tool, env.Parameters["note"] = secret, secret
		if _, err := ledger.Record(env); err != nil {
			t.Fatal(err)
		}
		if w.ids[tenant], err = w.queue.Submit(env); err != nil {
			t.Fatal(err)
		}
		old := envelope.NewEnvelope(env.Actor, "old task", envelope.ProtocolMCP, secret, "target", envelope.CapWrite)
		id, _ := w.queue.Submit(old)
		w.queue.Deny(id, "someone", secret)
		tracker.Record(tenant, "mock", secret, types.Usage{TotalTokens: 5})
		log.Add(RequestEntry{TenantID: tenant, Model: secret, PolicyHit: "p"})
		collector.Record(analytics.DataPoint{TenantID: tenant, Model: "m", Provider: "p"})
		scopes = append(scopes, budget.SpendScope{Scope: "tenant_model", ScopeID: tenant + ":" + secret, TenantID: tenant, Limit: 1})
		snapshots = append(snapshots, costopt.UsageSnapshot{TenantID: tenant, Model: "gpt-4o", RequestCount: 100, TotalTokens: 1_000_000, TotalCost: 5})
		w.audit.Log("x", "admin", "act", secret, "{}", tenant, "")
	}
	traces := telemetry.NewTraceStore(5)
	w.server = NewServer(tracker, cfg, provider.NewRegistry(), log, nil, &stubRolloutManager{},
		analytics.NewAdminAdapter(collector, analytics.NewAlertManager(nil)), budget.NewAdminAdapter(budget.NewManager(scopes), scopes),
		audit.NewAdminAdapter(w.audit), nil, costopt.NewAdminAdapter(costopt.NewEngine(costopt.DefaultCostRegistry(), 100), func() []costopt.UsageSnapshot { return snapshots }),
		evidence.NewAdminAdapter(ledger), approval.NewAdminAdapter(w.queue), &stubCredentialProvider{},
		WithTraceStore(traces), WithManifestProvider(&stubManifestProvider{}), WithCapabilityProvider(&stubCapabilityProvider{}),
		WithBehavioralProvider(&stubBehavioralProvider{}), WithResilienceProvider(&stubResilienceProvider{}))
	w.router = w.server.Router()
	return w
}

func (w *world) do(method, path, key, body string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	w.router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// waitForAudit returns the audit log as text once it contains all of want. Entries are
// written in the background.
func (w *world) waitForAudit(want ...string) string {
	w.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		entries, err := w.audit.Query(audit.QueryFilters{Limit: 100})
		if err != nil {
			w.t.Fatal(err)
		}
		data, _ := json.Marshal(entries)
		missing := ""
		for _, s := range want {
			if !strings.Contains(string(data), s) {
				missing = s
			}
		}
		if missing == "" {
			return string(data)
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the audit log lacks %s: %s", missing, data)
		}
	}
}

func gql(query string) string {
	data, _ := json.Marshal(map[string]string{"query": query})
	return string(data)
}

func TestTenantDataNeedsTheRightCaller(t *testing.T) {
	w := newWorld(t)
	w.waitForAudit("secret-of-red", "secret-of-blue")
	type endpoint struct {
		method, path, body string
		role               string // the lowest role that may use it
		silent             bool   // the response has no secret even for its owner
	}
	graphql := "/admin/v1/graphql"
	for _, e := range []endpoint{
		{path: "/admin/v1/usage", role: "viewer"},
		{path: "/admin/v1/tenants", role: "viewer"},
		{path: "/admin/v1/requests", role: "viewer"},
		{path: "/admin/v1/violations", role: "viewer"},
		{path: "/admin/v1/budgets", role: "viewer"},
		{path: "/admin/v1/analytics", role: "viewer", silent: true},
		{path: "/admin/v1/analytics/realtime", role: "viewer", silent: true},
		{path: "/admin/v1/alerts", role: "viewer", silent: true},
		{path: "/admin/v1/cost-recommendations", role: "viewer", silent: true},
		{path: "/admin/v1/approvals", role: "operator"},
		{path: "/admin/v1/approvals/history", role: "operator"},
		{path: "/admin/v1/evidence/sessions", role: "operator", silent: true},
		{path: "/admin/v1/audit", role: "operator"},
		{method: "POST", path: graphql, body: gql(`{ usage { raw } }`), role: "viewer"},
		{method: "POST", path: graphql, body: gql(`{ tenants violations budgets }`), role: "viewer"},
		{method: "POST", path: graphql, body: gql(`{ analytics alerts costRecommendations }`), role: "viewer", silent: true},
	} {
		if e.method == "" {
			e.method = "GET"
		}
		name := e.path + " " + e.body
		if code, body := w.do(e.method, e.path, "", e.body); code != http.StatusForbidden || strings.Contains(body, "secret-of") {
			t.Errorf("%s: anonymous got %d %s", name, code, body)
		}
		if code, _ := w.do(e.method, e.path, "no-such-key", e.body); code != http.StatusForbidden {
			t.Errorf("%s: a wrong key got %d", name, code)
		}
		code, _ := w.do(e.method, e.path, "red-viewer", e.body)
		if (code == http.StatusOK) != (e.role == "viewer") {
			t.Errorf("%s: viewer got %d", name, code)
		}
		for _, tenant := range []string{"red", "blue"} {
			other := map[string]string{"red": "blue", "blue": "red"}[tenant]
			code, body := w.do(e.method, e.path, tenant+"-admin", e.body)
			if code != http.StatusOK || strings.Contains(body, other) {
				t.Errorf("%s: the admin of %s got %d and data of %s: %s", name, tenant, code, other, body)
			}
			if !e.silent && !strings.Contains(body, "secret-of-"+tenant) {
				t.Errorf("%s: the admin of %s does not see its own data: %s", name, tenant, body)
			}
		}
		code, body := w.do(e.method, e.path, "global", e.body)
		if code != http.StatusOK || !e.silent && !(strings.Contains(body, "secret-of-red") && strings.Contains(body, "secret-of-blue")) {
			t.Errorf("%s: global scope must see both tenants: %d %s", name, code, body)
		}
	}
}

func TestDirectObjectLookupAcrossTenants(t *testing.T) {
	w := newWorld(t)
	for _, e := range []struct{ method, path string }{
		{"GET", "/admin/v1/approvals/" + w.ids["red"]},
		{"GET", "/admin/v1/evidence/sessions/main.red/export"},
		{"POST", "/admin/v1/evidence/sessions/main.red/verify"},
		{"GET", "/admin/v1/evidence/sessions/main.red/report"},
		{"GET", "/admin/v1/evidence/sessions/main.red/report.html"},
	} {
		if code, body := w.do(e.method, e.path, "red-operator", ""); code != http.StatusOK {
			t.Errorf("%s: owner got %d %s", e.path, code, body)
		}
		if code, _ := w.do(e.method, e.path, "global", ""); code != http.StatusOK {
			t.Errorf("%s: global scope got %d", e.path, code)
		}
		for key, want := range map[string]int{"": 403, "red-viewer": 403, "global-viewer": 403, "blue-admin": 404} {
			code, body := w.do(e.method, e.path, key, "")
			if code != want || strings.Contains(body, "secret-of") {
				t.Errorf("%s with key %q: want %d, got %d %s", e.path, key, want, code, body)
			}
		}
		// Another tenant's object and a missing one must look the same.
		_, foreign := w.do(e.method, e.path, "blue-admin", "")
		missing := strings.NewReplacer(w.ids["red"], "nope", "main.red", "nope").Replace(e.path)
		_, absent := w.do(e.method, missing, "blue-admin", "")
		if strings.NewReplacer(w.ids["red"], "nope", "main.red", "nope").Replace(foreign) != absent {
			t.Errorf("%s reveals that the object exists: %s / %s", e.path, foreign, absent)
		}
	}
	// The chain for actions without a tenant belongs to nobody but global scope.
	if code, _ := w.do("GET", "/admin/v1/evidence/sessions/main/export", "red-admin", ""); code != 404 {
		t.Errorf("unattributed evidence: got %d", code)
	}
}

func TestRequestParametersCannotWidenTheScope(t *testing.T) {
	w := newWorld(t)
	w.waitForAudit("secret-of-red", "secret-of-blue")
	if code, body := w.do("GET", "/admin/v1/audit?tenant_id=red", "blue-admin", ""); code != http.StatusForbidden || strings.Contains(body, "secret-of") {
		t.Errorf("audit of another tenant: %d %s", code, body)
	}
	_, body := w.do("POST", "/admin/v1/graphql", "blue-admin", gql(`{ usage(tenantId: "red") { raw } }`))
	if strings.Contains(body, "secret-of-red") {
		t.Errorf("GraphQL argument: %s", body)
	}
	_, body = w.do("POST", "/admin/v1/graphql", "blue-admin", gql(`{ audit }`))
	if strings.Contains(body, "secret-of-red") || !strings.Contains(body, "secret-of-blue") {
		t.Errorf("GraphQL audit: %s", body)
	}
	if _, body = w.do("POST", "/admin/v1/graphql", "red-viewer", gql(`{ audit }`)); !strings.Contains(body, "operator") || strings.Contains(body, "secret-of") {
		t.Errorf("GraphQL audit as viewer: %s", body)
	}
}

func TestDataWithoutATenantNeedsGlobalScope(t *testing.T) {
	w := newWorld(t)
	for _, path := range []string{
		"/admin/v1/credentials", "/admin/v1/tickets", "/admin/v1/tickets/tkt-1/verify", "/admin/v1/traces", "/admin/v1/traces/stats",
		"/admin/v1/edge/metrics", "/admin/v1/manifests", "/admin/v1/manifests/m-1", "/admin/v1/manifests/m-1/drift",
		"/admin/v1/sessions/sess-1/risk", "/admin/v1/resilience/backups",
	} {
		for key, want := range map[string]int{"": 403, "red-admin": 403, "global-viewer": 403, "global": 200} {
			if code, _ := w.do("GET", path, key, ""); code != want {
				t.Errorf("%s with key %q: want %d, got %d", path, key, want, code)
			}
		}
	}
	for _, e := range []struct{ method, path string }{
		{"POST", "/admin/v1/manifests"}, {"DELETE", "/admin/v1/manifests/m-1"}, {"POST", "/admin/v1/resilience/backup"},
		{"POST", "/admin/v1/credentials/cred-1/revoke"}, {"POST", "/admin/v1/tickets/tkt-1/revoke"},
	} {
		for _, key := range []string{"", "red-admin"} {
			if code, _ := w.do(e.method, e.path, key, "{}"); code != http.StatusForbidden {
				t.Errorf("%s %s with key %q: got %d", e.method, e.path, key, code)
			}
		}
	}
}

// The MCP gateway shares the policy engine, so a rollback changes the rules for the
// calls of every tenant.
func TestPolicyRollbackNeedsGlobalScope(t *testing.T) {
	w := newWorld(t)
	engine := toolpolicy.NewEngine([]toolpolicy.ToolRule{{Tool: "*", Decision: "allow"}}, "allow")
	store := toolpolicy.NewPolicyVersionStore(5)
	store.Snapshot(engine.Rules(), "allow", "initial")
	engine.ReplaceRules([]toolpolicy.ToolRule{{Tool: "*", Decision: "block"}}, "block")
	store.Snapshot(engine.Rules(), "block", "reload")
	w.server.policyVersionProvider = toolpolicy.NewVersionAdminAdapter(store, engine)
	for _, key := range []string{"", "red-viewer", "red-operator", "blue-admin", "global-viewer"} {
		if code, _ := w.do("POST", "/admin/v1/policy-versions/1/rollback", key, ""); code != http.StatusForbidden || engine.DefaultDecision() != "block" {
			t.Errorf("key %q: got %d, and the policy is now %q", key, code, engine.DefaultDecision())
		}
	}
	if code, body := w.do("POST", "/admin/v1/policy-versions/1/rollback", "global", ""); code != http.StatusOK || engine.DefaultDecision() != "allow" {
		t.Errorf("global scope: got %d %s", code, body)
	}
}

func TestGraphQLMutationsNeedAnOperator(t *testing.T) {
	w := newWorld(t)
	mutation := gql(`mutation { pauseRollout(id: "r") }`)
	if code, _ := w.do("POST", "/admin/v1/graphql", "", mutation); code != http.StatusForbidden {
		t.Errorf("anonymous mutation: got %d", code)
	}
	if _, body := w.do("POST", "/admin/v1/graphql", "red-viewer", mutation); !strings.Contains(body, "requires operator role") {
		t.Errorf("a viewer changed something: %s", body)
	}
	if _, body := w.do("POST", "/admin/v1/graphql", "red-operator", mutation); !strings.Contains(body, `"pauseRollout":true`) {
		t.Errorf("an operator could not: %s", body)
	}
}

// --- reviewer identity ---

func TestReviewerCannotBeSpoofed(t *testing.T) {
	const claim = `{"reviewer":"red-ann","reviewer_id":"red-ann","principal":"red-ann","tenant_id":"red","comment":"fine"}`
	for _, verb := range []string{"approve", "deny"} {
		w := newWorld(t)
		path := "/admin/v1/approvals/" + w.ids["red"] + "/" + verb
		for key, want := range map[string]int{
			"":             403, // anonymous
			"red-viewer":   403, // the requesting agent itself
			"red-unnamed":  403, // an admin key that names nobody
			"blue-unnamed": 403,
			"blue-admin":   404, // an admin of another tenant
		} {
			if code, body := w.do("POST", path, key, claim); code != want {
				t.Errorf("%s with key %q: want %d, got %d %s", verb, key, want, code, body)
			}
		}
		if item, _ := w.queue.Get(w.ids["red"]); item.Status != approval.StatusPending {
			t.Fatalf("a refused decision changed the item: %+v", item)
		}

		code, body := w.do("POST", path, "red-operator", claim)
		item, _ := w.queue.Get(w.ids["red"])
		if code != http.StatusOK || item.Reviewer != "red-oli" || !strings.Contains(body, `"reviewer":"red-oli"`) {
			t.Fatalf("%s must be recorded for the holder of the key: %d %+v", verb, code, item)
		}
		log := w.waitForAudit(`"actor":"red-oli"`, `"action":"approval.`+verb+`"`, `"action":"approval.`+verb+`_refused"`, "approval:"+w.ids["red"])
		if strings.Contains(log, `"actor":"red-ann"`) {
			t.Error("the audit log names the claimed reviewer")
		}
	}
}

func TestRequesterCannotApproveItsOwnAction(t *testing.T) {
	w := newWorld(t)
	// The agent also got hold of an operator key bound to its principal.
	w.server.cfg.Tenants[0].APIKeys = append(w.server.cfg.Tenants[0].APIKeys, config.APIKeyEntry{Key: "agent-op", Role: "operator", Principal: "red-agent"})
	code, body := w.do("POST", "/admin/v1/approvals/"+w.ids["red"]+"/approve", "agent-op", `{"reviewer":"red-ann"}`)
	if code != http.StatusForbidden {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestGlobalScopeMayReviewAnyTenant(t *testing.T) {
	w := newWorld(t)
	if code, body := w.do("POST", "/admin/v1/approvals/"+w.ids["blue"]+"/approve", "global", `{}`); code != http.StatusOK || !strings.Contains(body, `"reviewer":"gwen"`) {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestDuplicateTestActionIsAConflict(t *testing.T) {
	w := newWorld(t)
	w.server.toolPolicyProvider = reviewEverything{}
	const action = `{"protocol":"git","tool":"t","target":"x"}`
	if code, _ := w.do("POST", "/admin/v1/test-action", "", action); code != http.StatusForbidden {
		t.Fatalf("anonymous callers must not fill the queue, got %d", code)
	}
	code, body := w.do("POST", "/admin/v1/test-action", "red-operator", action)
	if code != http.StatusOK {
		t.Fatalf("got %d %s", code, body)
	}
	var first struct {
		ID string `json:"approval_id"`
	}
	json.Unmarshal([]byte(body), &first)
	if code, body = w.do("POST", "/admin/v1/test-action", "red-operator", action); code != http.StatusConflict || !strings.Contains(body, first.ID) {
		t.Fatalf("want a conflict that names %s, got %d %s", first.ID, code, body)
	}
	w.waitForAudit("approval.duplicate_refused", first.ID)
}
