package mcpgw

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/approval"
	"github.com/saivedant169/AegisFlow/internal/config"
	"github.com/saivedant169/AegisFlow/internal/envelope"
	"github.com/saivedant169/AegisFlow/internal/evidence"
	"github.com/saivedant169/AegisFlow/internal/middleware"
	"github.com/saivedant169/AegisFlow/internal/toolpolicy"
)

// as attaches an identity the way the authentication middleware does.
func as(r *http.Request, tenant, principal string) *http.Request {
	ctx := context.WithValue(r.Context(), middleware.TenantContextKey, &config.TenantConfig{ID: tenant})
	return r.WithContext(context.WithValue(ctx, middleware.PrincipalContextKey, principal))
}

type rig struct {
	t         *testing.T
	srv       *httptest.Server
	gateway   *Gateway
	approvals *approval.Queue
	evidence  *evidence.SessionChain

	mu        sync.Mutex
	forwarded []string // tools/call params that reached the upstream
}

func (r *rig) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.forwarded...)
}

// newRig runs the gateway behind the production middleware, with real API keys.
func newRig(t *testing.T, queueSize int) *rig {
	t.Helper()
	r := &rig{t: t, approvals: approval.NewQueue(queueSize), evidence: evidence.NewSessionChain("test")}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var rpc JSONRPCRequest
		json.NewDecoder(req.Body).Decode(&rpc)
		r.mu.Lock()
		r.forwarded = append(r.forwarded, string(rpc.Params))
		r.mu.Unlock()
		json.NewEncoder(w).Encode(JSONRPCResponse{JSONRPC: "2.0", ID: rpc.ID, Result: json.RawMessage(`{"ok":true}`)})
	}))
	t.Cleanup(upstream.Close)

	engine := toolpolicy.NewEngine([]toolpolicy.ToolRule{
		{Protocol: "mcp", Tool: "repo.get_*", Decision: "allow"},
		{Protocol: "mcp", Tool: "repo.create_branch", Decision: "allow"},
		{Protocol: "mcp", Tool: "repo.merge*", Decision: "review"},
	}, "block")
	gw := NewGateway(engine, r.evidence, r.approvals, []UpstreamConfig{{Name: "up", URL: upstream.URL, Tools: []string{"*"}, Capabilities: map[string]envelope.Capability{
		"repo.get_file": envelope.CapRead, "repo.create_branch": envelope.CapWrite, "repo.merge": envelope.CapDeploy,
		"repo.merge_all": envelope.CapDeploy, "repo.delete": envelope.CapDelete}}})
	r.gateway = gw
	cfg := &config.Config{Tenants: []config.TenantConfig{
		{ID: "a", APIKeys: []config.APIKeyEntry{
			{Key: "alice-key", Principal: "alice"}, {Key: "bob-key", Principal: "bob"}, {Key: "shared-key"}}},
		{ID: "b", APIKeys: []config.APIKeyEntry{{Key: "other-alice-key", Principal: "alice"}}},
	}}
	r.srv = httptest.NewServer(middleware.OptionalAuth(cfg)(gw))
	t.Cleanup(r.srv.CloseClientConnections)
	return r
}

func (r *rig) post(path, key, params string) *http.Response {
	r.t.Helper()
	return r.postWithToken(path, key, "", params)
}

func (r *rig) postWithToken(path, key, token, params string) *http.Response {
	r.t.Helper()
	body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":` + params + `}`
	req, _ := http.NewRequest(http.MethodPost, r.srv.URL+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	if token != "" {
		req.Header.Set(sessionTokenHeader, token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	return resp
}

// transport performs one tools/call and returns the response.
type transport func(key, params string) JSONRPCResponse

func (r *rig) direct(key, params string) JSONRPCResponse {
	resp := r.post("/mcp", key, params)
	defer resp.Body.Close()
	var rpc JSONRPCResponse
	if err := json.NewDecoder(resp.Body).Decode(&rpc); err != nil {
		r.t.Fatal(err)
	}
	return rpc
}

func (r *rig) openSSE(key string) (*http.Response, string) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, r.srv.URL+"/sse", nil)
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	return stream, readEndpointEvent(r.t, stream)
}

// sse keeps one stream per key, so that retries stay in the same session.
func (r *rig) sse() transport {
	type conn struct {
		stream *http.Response
		path   string
	}
	open := map[string]conn{}
	return func(key, params string) JSONRPCResponse {
		c, ok := open[key]
		if !ok {
			c.stream, c.path = r.openSSE(key)
			open[key] = c
		}
		r.postWithToken(c.path, key, c.stream.Header.Get(sessionTokenHeader), params).Body.Close()
		return readMessageEvent(r.t, c.stream)
	}
}

func bothTransports(t *testing.T, queueSize int, test func(*testing.T, *rig, transport)) {
	t.Run("direct", func(t *testing.T) { r := newRig(t, queueSize); test(t, r, r.direct) })
	t.Run("sse", func(t *testing.T) { r := newRig(t, queueSize); test(t, r, r.sse()) })
}

func wantCode(t *testing.T, what string, resp JSONRPCResponse, code int) {
	t.Helper()
	got := 0
	if resp.Error != nil {
		got = resp.Error.Code
	}
	if got != code {
		t.Fatalf("%s: want code %d, got %d (%+v)", what, code, got, resp.Error)
	}
}

func (r *rig) approveOnly() {
	r.t.Helper()
	pending := r.approvals.Pending()
	if len(pending) != 1 {
		r.t.Fatalf("want 1 pending approval, got %d", len(pending))
	}
	if _, err := r.approvals.Approve(pending[0].ID, "carol", "ok"); err != nil {
		r.t.Fatal(err)
	}
}

const merge = `{"name":"repo.merge","arguments":{"repo":"x","pr":1}}`

func TestApprovalAuthorizesOnlyTheExactCallOnce(t *testing.T) {
	bothTransports(t, 100, func(t *testing.T, r *rig, call transport) {
		wantCode(t, "first attempt", call("alice-key", merge), codeApprovalRequired)
		wantCode(t, "retry while pending", call("alice-key", merge), codeApprovalRequired)
		r.approveOnly() // also proves that the retry did not queue a second request

		for name, c := range map[string][2]string{
			"different argument":  {"alice-key", `{"name":"repo.merge","arguments":{"repo":"x","pr":2}}`},
			"different target":    {"alice-key", `{"name":"repo.merge","arguments":{"repo":"y","pr":1}}`},
			"extra argument":      {"alice-key", `{"name":"repo.merge","arguments":{"repo":"x","pr":1,"force":true}}`},
			"different tool":      {"alice-key", `{"name":"repo.merge_all","arguments":{"repo":"x","pr":1}}`},
			"different principal": {"bob-key", merge},
			"different tenant":    {"other-alice-key", merge},
		} {
			wantCode(t, name, call(c[0], c[1]), codeApprovalRequired)
		}
		if n := len(r.calls()); n != 0 {
			t.Fatalf("nothing may reach the upstream yet, got %d calls", n)
		}
		wantCode(t, "exact call", call("alice-key", merge), 0)
		wantCode(t, "replay", call("alice-key", merge), codeApprovalRequired)
		if n := len(r.calls()); n != 1 {
			t.Fatalf("want exactly 1 upstream call, got %d", n)
		}
	})
}

func TestExpiredApprovalIsDenied(t *testing.T) {
	bothTransports(t, 100, func(t *testing.T, r *rig, call transport) {
		r.approvals.Timeout = 300 * time.Millisecond
		wantCode(t, "first attempt", call("alice-key", merge), codeApprovalRequired)
		r.approveOnly()
		time.Sleep(350 * time.Millisecond)
		wantCode(t, "after expiry", call("alice-key", merge), codeApprovalRequired)
		if len(r.calls()) != 0 {
			t.Fatal("an expired approval must not run the tool")
		}
	})
}

func TestFullQueueIsNotReportedAsPending(t *testing.T) {
	bothTransports(t, 0, func(t *testing.T, r *rig, call transport) {
		resp := call("alice-key", merge)
		wantCode(t, "full queue", resp, codeUnavailable)
		if !strings.Contains(resp.Error.Message, "not queued") {
			t.Fatalf("the message must say that nothing is pending: %s", resp.Error.Message)
		}
	})
}

func TestUnattributedCallsMayOnlyRead(t *testing.T) {
	bothTransports(t, 100, func(t *testing.T, r *rig, call transport) {
		for _, key := range []string{"", "shared-key"} { // no key, or a key without a principal
			wantCode(t, "review", call(key, merge), codeNoIdentity)
			wantCode(t, "allowed write", call(key, `{"name":"repo.create_branch","arguments":{}}`), codeNoIdentity)
			wantCode(t, "allowed read", call(key, `{"name":"repo.get_file","arguments":{}}`), 0)
		}
		if n := len(r.approvals.Pending()); n != 0 {
			t.Fatalf("unattributed calls must not reach reviewers, got %d", n)
		}
		if n := len(r.calls()); n != 2 {
			t.Fatalf("only the reads may reach the upstream, got %d calls", n)
		}
	})
}

func TestEveryCallLeavesVerifiableEvidence(t *testing.T) {
	bothTransports(t, 100, func(t *testing.T, r *rig, call transport) {
		call("alice-key", merge)
		r.approveOnly()
		call("alice-key", merge)
		call("alice-key", `{"name":"repo.delete","arguments":{}}`)
		records := r.evidence.Records()
		if len(records) != 3 || !evidence.Verify(records).Valid {
			t.Fatalf("want 3 linked records, got %d", len(records))
		}
		run := records[1].Envelope
		if run.Actor.TenantID != "a" || run.Actor.ID != "alice" || !strings.Contains(run.Justification, "by carol") {
			t.Fatalf("evidence must name the caller and the approval: %+v", run)
		}
		if records[2].Envelope.PolicyDecision != envelope.DecisionBlock {
			t.Fatal("a blocked call must be recorded as blocked")
		}
	})
}

// With duplicate or differently cased keys, two JSON parsers can read two
// different calls from the same bytes. The upstream must get what was evaluated.
func TestUpstreamReceivesWhatWasEvaluated(t *testing.T) {
	bothTransports(t, 100, func(t *testing.T, r *rig, call transport) {
		wantCode(t, "smuggled name", call("alice-key",
			`{"name":"repo.delete","Name":"repo.get_file","arguments":{"id":9007199254740993},"extra":1}`), 0)
		if got := r.calls()[0]; got != `{"name":"repo.get_file","arguments":{"id":9007199254740993}}` {
			t.Fatalf("forwarded %s", got)
		}
		large := func(id string) string { return `{"name":"repo.merge","arguments":{"id":` + id + `}}` }
		wantCode(t, "large id", call("alice-key", large("9007199254740992")), codeApprovalRequired)
		r.approveOnly()
		wantCode(t, "neighbouring large id", call("alice-key", large("9007199254740993")), codeApprovalRequired)
	})
}

func TestSSESessionBelongsToItsOwner(t *testing.T) {
	r := newRig(t, 100)
	_, path := r.openSSE("alice-key")
	for _, key := range []string{"", "bob-key", "other-alice-key"} {
		resp := r.post(path, key, merge)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte("session not found")) {
			t.Fatalf("key %q must not reach alice's session, got %d", key, resp.StatusCode)
		}
	}
	if resp := r.post("/mcp", "wrong-key", merge); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an invalid key must be rejected, got %d", resp.StatusCode)
	}
}
