package mcpgw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/saivedant169/AegisFlow/internal/approval"
	"github.com/saivedant169/AegisFlow/internal/envelope"
	"github.com/saivedant169/AegisFlow/internal/evidence"
	"github.com/saivedant169/AegisFlow/internal/middleware"
	"github.com/saivedant169/AegisFlow/internal/toolpolicy"
)

// JSON-RPC 2.0 types

// JSONRPCRequest is a JSON-RPC 2.0 request.
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSONRPCResponse is a JSON-RPC 2.0 response.
type JSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *JSONRPCError   `json:"error,omitempty"`
}

// JSONRPCError is a JSON-RPC 2.0 error object.
type JSONRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// JSON-RPC error codes returned for tools/call.
const (
	codeUpstream         = -32000
	codeBlocked          = -32001
	codeApprovalRequired = -32002 // the request is in the approval queue
	codeNoUpstream       = -32003
	codeNoIdentity       = -32004
	codeUnavailable      = -32005 // governance could not do its job, so nothing ran
	codeInFlight         = -32006 // the same approved call is being carried out right now
	codeOutcomeUnknown   = -32007 // the approved call was sent, but may or may not have run
)

const (
	sseKeepAlive    = 25 * time.Second
	sseWriteTimeout = 15 * time.Second
)

// ToolCallParams represents the parameters for a tools/call request.
type ToolCallParams struct {
	Name      string          `json:"name"`
	Arguments map[string]any  `json:"arguments"`
	Meta      json.RawMessage `json:"_meta,omitempty"`
}

// identity is the caller as established by the authentication middleware. The
// zero value is an anonymous caller.
type identity struct {
	tenant    string
	principal string
}

func identityOf(r *http.Request) identity {
	tenant := middleware.TenantFromContext(r.Context())
	if tenant == nil {
		return identity{}
	}
	return identity{tenant: tenant.ID, principal: middleware.PrincipalFromContext(r.Context())}
}

// named reports whether the identity stands for one caller. Anonymous callers, and
// callers whose keys name no principal, cannot be told apart from one another.
func (i identity) named() bool { return i.tenant != "" && i.principal != "" }

// UpstreamConfig configures an upstream MCP server.
type UpstreamConfig struct {
	Name  string   `json:"name"`
	URL   string   `json:"url"`
	Tools []string `json:"tools"` // glob patterns for tool names this upstream handles
	// Capabilities declares what each tool can do, by its exact name. The gateway never
	// guesses from a name: a tool that is missing here, or has an invalid value, is
	// treated as one that could do anything (envelope.CapUnknown).
	Capabilities map[string]envelope.Capability `json:"capabilities"`
}

// capability returns the declared capability of a tool, or CapUnknown.
func (u *UpstreamConfig) capability(tool string) envelope.Capability {
	if u != nil {
		if c := u.Capabilities[tool]; c.Declared() {
			return c
		}
	}
	return envelope.CapUnknown
}

// Gateway is an MCP gateway proxy that intercepts tool calls for policy evaluation.
type Gateway struct {
	policyEngine *toolpolicy.Engine
	evidence     evidence.Recorder
	approvals    *approval.Queue
	upstreams    []UpstreamConfig
	client       *http.Client
	sse          *SSEManager
}

// NewGateway creates a new MCP gateway.
// evidence and approvals may be nil if not available.
func NewGateway(pe *toolpolicy.Engine, ev evidence.Recorder, aq *approval.Queue, upstreams []UpstreamConfig) *Gateway {
	return &Gateway{
		policyEngine: pe,
		evidence:     ev,
		approvals:    aq,
		upstreams:    upstreams,
		client:       &http.Client{Timeout: 30 * time.Second},
		sse:          NewSSEManager(),
	}
}

// ServeHTTP routes incoming requests to the appropriate handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path

	// GET /sse -> SSE stream
	if r.Method == http.MethodGet && p == "/sse" {
		g.handleSSE(w, r)
		return
	}

	// POST /mcp/session/{id} -> SSE-backed JSON-RPC
	if r.Method == http.MethodPost && strings.HasPrefix(p, "/mcp/session/") {
		sessionID := strings.TrimPrefix(p, "/mcp/session/")
		if sessionID == "" {
			http.Error(w, "missing session id", http.StatusBadRequest)
			return
		}
		g.handleSessionMessage(w, r, sessionID)
		return
	}

	// POST /mcp -> direct JSON-RPC (original behaviour)
	if r.Method == http.MethodPost {
		g.handleDirectMessage(w, r)
		return
	}

	g.writeError(w, nil, -32600, "method not allowed")
}

// handleDirectMessage is the original synchronous POST /mcp handler.
func (g *Gateway) handleDirectMessage(w http.ResponseWriter, r *http.Request) {
	var req JSONRPCRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes)).Decode(&req); err != nil {
		g.writeError(w, nil, -32700, "parse error")
		return
	}

	switch req.Method {
	case "tools/call":
		// The header only narrows what an approval matches; it never identifies the caller.
		g.writeResponse(w, g.processToolCall(identityOf(r), "direct:"+r.Header.Get("Mcp-Session-Id"), &req, nil))
	case "tools/list":
		g.handleToolsList(w, &req)
	case "initialize":
		g.handleInitialize(w, &req)
	case "notifications/initialized":
		w.WriteHeader(http.StatusOK)
	default:
		g.writeResult(w, req.ID, json.RawMessage(`{}`))
	}
}

// handleSSE establishes an SSE stream. The server sends an "endpoint" event
// with the URL the client should POST JSON-RPC messages to, then keeps the
// connection open and streams responses back as "message" events.
func (g *Gateway) handleSSE(w http.ResponseWriter, r *http.Request) {
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	// Every GET opens a new session. A client that reconnects cannot name an old one,
	// so there is no way to ask for another caller's events.
	session, token, err := g.sse.open(identityOf(r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer g.sse.RemoveSession(session.ID)
	if token != "" {
		w.Header().Set(sessionTokenHeader, token)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")

	// The server's timeouts are for ordinary requests and would cut the stream while an
	// approval is still pending. Each write gets its own deadline instead. A writer
	// without deadlines has no timeouts to lift, so these errors do not matter.
	stream := http.NewResponseController(w)
	_ = stream.SetReadDeadline(time.Time{})
	write := func(text string) error {
		_ = stream.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
		if _, err := io.WriteString(w, text); err != nil {
			return err
		}
		return stream.Flush()
	}

	// Send the endpoint event so the client knows where to POST.
	endpointURL := fmt.Sprintf("/mcp/session/%s", session.ID)
	evt := SSEEvent{Event: "endpoint", Data: endpointURL}
	if write(evt.Format()) != nil {
		return
	}

	// Keep the connection open, forwarding events until the client disconnects. A failed
	// write ends the session, so that no call runs whose result cannot be delivered. The
	// keep-alive comments find a dead connection when there are no events.
	ctx := r.Context()
	keepAlive := time.NewTicker(sseKeepAlive)
	defer keepAlive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-session.Done:
			return
		case ev := <-session.Events:
			if write(ev.Format()) != nil {
				return
			}
		case <-keepAlive.C:
			if write(": keep-alive\n\n") != nil {
				return
			}
		}
	}
}

// handleSessionMessage receives a JSON-RPC request via POST and delivers the
// response through the corresponding SSE stream.
func (g *Gateway) handleSessionMessage(w http.ResponseWriter, r *http.Request, sessionID string) {
	session := g.sse.GetSession(sessionID)
	// A session belongs to whoever opened it. Someone else's looks nonexistent.
	if session == nil || !session.admits(identityOf(r), r.Header.Get(sessionTokenHeader)) {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}

	var req JSONRPCRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes)).Decode(&req); err != nil {
		http.Error(w, "parse error", http.StatusBadRequest)
		return
	}

	// Return 202 immediately; the real response goes through SSE.
	w.WriteHeader(http.StatusAccepted)

	// Process asynchronously so we don't block the POST.
	go g.processSessionRequest(session, &req)
}

// processSessionRequest evaluates a JSON-RPC request and pushes the response
// onto the SSE session's event channel.
func (g *Gateway) processSessionRequest(session *SSESession, req *JSONRPCRequest) {
	var resp JSONRPCResponse
	send := func(message any) {
		data, _ := json.Marshal(message)
		select {
		case session.Events <- SSEEvent{Event: "message", Data: string(data)}:
		case <-session.Done:
		}
	}

	switch req.Method {
	case "initialize":
		resp = g.buildInitializeResponse(req)
	case "notifications/initialized":
		// Silent acknowledgement – nothing to send back.
		return
	case "tools/call":
		resp = g.processToolCall(session.owner, "sse:"+session.ID, req, func(params json.RawMessage) {
			send(JSONRPCRequest{JSONRPC: "2.0", Method: "notifications/progress", Params: params})
		})
	case "tools/list":
		resp = g.processToolsList(req)
	default:
		resp = JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{}`)}
	}

	send(resp)
}

// handleInitialize responds to the MCP initialize handshake over direct HTTP.
func (g *Gateway) handleInitialize(w http.ResponseWriter, req *JSONRPCRequest) {
	resp := g.buildInitializeResponse(req)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (g *Gateway) buildInitializeResponse(req *JSONRPCRequest) JSONRPCResponse {
	result, _ := json.Marshal(map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo": map[string]any{
			"name":    "aegisflow-mcp-gateway",
			"version": "0.7.0",
		},
	})
	return JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result}
}

// formatUpstreamError builds a user-friendly error message for when the
// gateway cannot reach an upstream. It includes the tool name, the upstream
// name from config, the original error, and a remediation hint pointing at
// the configured URL. The URL is taken from config and is safe to expose;
// no credentials are included.
func formatUpstreamError(toolName string, upstream *UpstreamConfig, err error) string {
	return fmt.Sprintf(
		"upstream %q unreachable for tool %q: %s; check that the upstream is running at %s",
		upstream.Name, toolName, err.Error(), upstream.URL,
	)
}

// parseToolCall decodes tools/call parameters. Numbers keep their exact text, so
// that two different large integers never look alike to policy or approval.
func parseToolCall(raw json.RawMessage) (ToolCallParams, error) {
	var params ToolCallParams
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&params); err != nil {
		return params, err
	}
	if params.Name == "" {
		return params, errors.New("tool name is required")
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	return params, nil
}

// processToolCall applies policy, identity and approval to one tools/call. The
// direct and SSE transports both use it, so they cannot diverge. relay delivers
// progress notifications to this caller; it is nil if the transport cannot.
func (g *Gateway) processToolCall(caller identity, sessionID string, req *JSONRPCRequest, relay func(json.RawMessage)) JSONRPCResponse {
	fail := func(code int, message string) JSONRPCResponse {
		return JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &JSONRPCError{Code: code, Message: message}}
	}

	params, err := parseToolCall(req.Params)
	if err != nil {
		return fail(-32602, "invalid params")
	}
	meta, token, err := parseMeta(params.Meta)
	if err != nil {
		return fail(-32602, "invalid params: "+err.Error())
	}

	upstream := g.findUpstream(params.Name)
	actor := envelope.ActorInfo{Type: "agent", ID: caller.principal, SessionID: sessionID, TenantID: caller.tenant}
	env := envelope.NewEnvelope(
		actor,
		"mcp-session",
		envelope.ProtocolMCP,
		params.Name,
		params.Name, // use tool name as target
		upstream.capability(params.Name),
	)
	env.Parameters = params.Arguments

	decision := g.policyEngine.Evaluate(env)
	env.PolicyDecision = decision

	// Anything that is reviewed, or that may change something, needs a caller we can name.
	mayWrite := env.RequestedCapability != envelope.CapRead
	unidentified := !env.HasIdentity() && decision != envelope.DecisionBlock &&
		(decision == envelope.DecisionReview || mayWrite)
	if unidentified {
		env.PolicyDecision = envelope.DecisionBlock
		env.Justification = "refused: " + envelope.ErrNoIdentity.Error()
	}

	// Reserve the approval before recording, so the evidence shows why the call went
	// ahead. Request one only after recording: reviewers then see the evidence hash, and
	// an action without evidence is not put before them.
	var (
		reserved  *approval.Reservation
		pendingID string
		queueErr  error
	)
	if decision == envelope.DecisionReview && !unidentified && g.approvals != nil {
		reserved, pendingID, queueErr = g.approvals.Reserve(env)
		if reserved != nil {
			// If anything below forgets to finish the reservation, or panics, the
			// approval is spent and not reusable.
			defer reserved.Abandon()
			env.Justification = "approval " + reserved.Item().ID + " by " + reserved.Item().Reviewer
		}
	}

	middleware.RecordPolicyDecision(string(env.PolicyDecision), string(env.Protocol))
	if g.evidence != nil {
		if _, err := g.evidence.Record(env); err != nil {
			if reserved != nil {
				reserved.Release()
			}
			log.Printf("[mcpgw] evidence for %q was not recorded: %v", params.Name, err)
			return fail(codeUnavailable, "evidence could not be recorded; the tool was not called: "+params.Name)
		}
	}
	if decision == envelope.DecisionReview && !unidentified && g.approvals != nil &&
		reserved == nil && pendingID == "" && queueErr == nil {
		pendingID, queueErr = g.approvals.SubmitOnce(env)
	}

	switch {
	case unidentified:
		log.Printf("[mcpgw] REFUSED unattributed tool call: %q", params.Name)
		return fail(codeNoIdentity, "tool call requires an API key bound to a principal: "+params.Name)
	case decision == envelope.DecisionBlock:
		log.Printf("[mcpgw] BLOCKED tool call: %q", params.Name)
		return fail(codeBlocked, "tool call blocked by policy: "+params.Name)
	case decision == envelope.DecisionReview && reserved == nil:
		switch {
		case g.approvals == nil:
			return fail(codeUnavailable, "tool call requires approval, but approvals are not enabled: "+params.Name)
		case errors.Is(queueErr, approval.ErrInFlight):
			return fail(codeInFlight, "this approved tool call is already being carried out: "+params.Name+" (approval "+pendingID+")")
		case queueErr != nil:
			log.Printf("[mcpgw] approval request for %q was not queued: %v", params.Name, queueErr)
			return fail(codeUnavailable, "tool call requires approval, but the request was not queued ("+queueErr.Error()+"): "+params.Name)
		}
		log.Printf("[mcpgw] REVIEW REQUIRED for tool call: %q (approval %s)", params.Name, pendingID)
		return fail(codeApprovalRequired, "tool call requires approval: "+params.Name+" (approval "+pendingID+")")
	case decision == envelope.DecisionReview:
		log.Printf("[mcpgw] APPROVED tool call: %q", params.Name)
	case decision == envelope.DecisionAllow:
		log.Printf("[mcpgw] ALLOWED tool call: %q", params.Name)
	default:
		return fail(codeBlocked, "unknown policy decision")
	}

	approvalID := ""
	if reserved != nil {
		approvalID = reserved.Item().ID
		// The reviewer did not see _meta. Only the progress token goes with the call: it
		// says where to report progress and is not input to the tool.
		meta = nil
		if token != nil {
			meta = map[string]json.RawMessage{"progressToken": token}
		}
	}
	// notSent undoes the reservation for a call that never left the gateway.
	notSent := func(code int, message string) JSONRPCResponse {
		if reserved != nil {
			reserved.Release()
			g.recordOutcome(env, "approval "+approvalID+" is still unused: the call was not sent")
		}
		return fail(code, message)
	}

	if upstream == nil {
		return notSent(codeNoUpstream, "no upstream configured for tool: "+params.Name)
	}
	params.Meta = nil
	if len(meta) > 0 {
		if params.Meta, err = json.Marshal(meta); err != nil {
			return notSent(-32602, "invalid params")
		}
	}
	// Forward what was evaluated, not the original bytes: with duplicate or
	// differently cased keys the upstream could read another tool or argument.
	forwarded, err := json.Marshal(params)
	if err != nil {
		return notSent(-32602, "invalid params")
	}
	resp, sent, err := g.proxyToUpstream(upstream,
		&JSONRPCRequest{JSONRPC: "2.0", ID: req.ID, Method: "tools/call", Params: forwarded},
		approvalID, progress{token: token, relay: relay})
	switch {
	case err == nil:
		// The upstream answered, so it handled the call, even if with an error.
		if reserved != nil {
			reserved.Commit()
		}
		return *resp
	case !sent:
		return notSent(codeUpstream, formatUpstreamError(params.Name, upstream, err))
	case reserved != nil:
		reserved.Abandon()
		log.Printf("[mcpgw] OUTCOME UNKNOWN for approved tool call: %q (approval %s)", params.Name, approvalID)
		g.recordOutcome(env, "approval "+approvalID+" is spent: the call was sent, but its outcome is unknown")
		return fail(codeOutcomeUnknown, "the approved call was sent, but its outcome is unknown; check whether it took effect before asking for a new approval: "+
			formatUpstreamError(params.Name, upstream, err))
	default:
		return fail(codeUpstream, formatUpstreamError(params.Name, upstream, err))
	}
}

// recordOutcome adds a record that says how an approved call ended, if it did not
// simply succeed. The record that authorized the call is already in the chain.
func (g *Gateway) recordOutcome(call *envelope.ActionEnvelope, outcome string) {
	if g.evidence == nil {
		return
	}
	env := *call
	env.ID = uuid.NewString()
	env.Timestamp = time.Now().UTC()
	env.Justification = outcome
	if _, err := g.evidence.Record(&env); err != nil {
		log.Printf("[mcpgw] outcome was not recorded (%s): %v", outcome, err)
	}
}

// processToolsList evaluates a tools/list request and returns the response.
func (g *Gateway) processToolsList(req *JSONRPCRequest) JSONRPCResponse {
	for _, up := range g.upstreams {
		resp, _, err := g.proxyToUpstream(&up, req, "", progress{})
		if err == nil && resp.Error == nil {
			return *resp
		}
	}
	return JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"tools":[]}`)}
}

func (g *Gateway) handleToolsList(w http.ResponseWriter, req *JSONRPCRequest) {
	// Proxy tools/list to upstreams and return the first successful response
	for _, up := range g.upstreams {
		resp, _, err := g.proxyToUpstream(&up, req, "", progress{})
		if err == nil && resp.Error == nil {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
			return
		}
	}
	// No upstreams or all failed: return empty tools list
	g.writeResult(w, req.ID, json.RawMessage(`{"tools":[]}`))
}

func (g *Gateway) findUpstream(toolName string) *UpstreamConfig {
	for i := range g.upstreams {
		for _, pattern := range g.upstreams[i].Tools {
			if matched, _ := path.Match(pattern, toolName); matched {
				return &g.upstreams[i]
			}
		}
	}
	return nil
}

func (g *Gateway) writeResponse(w http.ResponseWriter, resp JSONRPCResponse) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (g *Gateway) writeError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &JSONRPCError{Code: code, Message: message},
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (g *Gateway) writeResult(w http.ResponseWriter, id json.RawMessage, result json.RawMessage) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}
