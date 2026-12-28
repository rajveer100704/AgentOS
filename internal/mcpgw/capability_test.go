package mcpgw

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/saivedant169/AegisFlow/internal/approval"
	"github.com/saivedant169/AegisFlow/internal/envelope"
	"github.com/saivedant169/AegisFlow/internal/evidence"
	"github.com/saivedant169/AegisFlow/internal/toolpolicy"
)

// Invariant: what a tool may do comes from its declaration, never from its name.

func callAs(gw *Gateway, caller identity, tool string) JSONRPCResponse {
	return gw.processToolCall(caller, "s", &JSONRPCRequest{ID: []byte(`1`), Params: []byte(`{"name":"` + tool + `"}`)}, nil)
}

func TestReadLikeNamesDoNotGrantAnonymousAccess(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer upstream.Close()
	ev := evidence.NewSessionChain("s")
	gw := NewGateway(toolpolicy.NewEngine(nil, "allow"), ev, nil, []UpstreamConfig{{
		Name: "u", URL: upstream.URL, Tools: []string{"*"},
		Capabilities: map[string]envelope.Capability{
			"repo.get_file":       envelope.CapRead,
			"repo.get_and_delete": envelope.CapDelete, // reads like a read, declared as a delete
			"repo.list_typo":      "raed",             // invalid values must not count as read
		},
	}})

	for _, tool := range []string{
		"repo.get_and_delete", "repo.list_typo",
		// not declared: similar names, aliases and other spellings
		"repo.get_everything", "repo.search_replace", "get_file", "repo.get_file2", "repo.get_file ",
		"Repo.get_file", "repo.Get_file", "other.get_file", "repo.get_file.get_file", "repo.show_ｆile",
	} {
		wantCode(t, "anonymous "+tool, callAs(gw, identity{}, tool), codeNoIdentity)
	}
	if calls != 0 {
		t.Fatalf("%d refused calls reached the upstream", calls)
	}
	wantCode(t, "declared read", callAs(gw, identity{}, "repo.get_file"), 0)
	wantCode(t, "undeclared tool, named caller", callAs(gw, identity{"a", "alice"}, "repo.get_everything"), 0)
	records := ev.Records()
	if got := records[len(records)-1].Envelope.RequestedCapability; got != envelope.CapUnknown {
		t.Fatalf("evidence must say that the capability is not known, got %q", got)
	}
}

func TestRenamingADeleteToolDoesNotEvadeACapabilityRule(t *testing.T) {
	gw := NewGateway(toolpolicy.NewEngine([]toolpolicy.ToolRule{
		{Protocol: "*", Tool: "*", Capability: "delete", Decision: "block"},
		{Protocol: "mcp", Tool: "*", Capability: "write", Decision: "review"},
		{Protocol: "mcp", Tool: "*", Capability: "read", Decision: "allow"},
	}, "allow"), nil, approval.NewQueue(10), []UpstreamConfig{{
		Name: "u", URL: "http://127.0.0.1:0", Tools: []string{"*"},
		Capabilities: map[string]envelope.Capability{
			"repo.delete": envelope.CapDelete, "repo.get_rid_of": envelope.CapDelete, "repo.update": envelope.CapWrite,
		},
	}})
	alice := identity{"a", "alice"}
	wantCode(t, "declared delete", callAs(gw, alice, "repo.delete"), codeBlocked)
	wantCode(t, "delete with a read-like name", callAs(gw, alice, "repo.get_rid_of"), codeBlocked)
	wantCode(t, "undeclared tool", callAs(gw, alice, "repo.get_lost"), codeBlocked)
	wantCode(t, "declared write", callAs(gw, alice, "repo.update"), codeApprovalRequired)
}

// The upstream that serves the call decides. Another upstream's declaration of the
// same name says nothing about it.
func TestCapabilityComesFromTheServingUpstream(t *testing.T) {
	gw := NewGateway(toolpolicy.NewEngine(nil, "allow"), nil, nil, []UpstreamConfig{
		{Name: "first", URL: "http://127.0.0.1:0", Tools: []string{"x.*"}},
		{Name: "second", URL: "http://127.0.0.1:0", Tools: []string{"*"}, Capabilities: map[string]envelope.Capability{"x.get": envelope.CapRead}},
	})
	wantCode(t, "served by first", callAs(gw, identity{}, "x.get"), codeNoIdentity)
}
