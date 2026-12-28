package mcpgw

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
)

const (
	maxRequestBytes  = 8 << 20  // one JSON-RPC request from a client
	maxResponseBytes = 32 << 20 // one upstream response, including its notifications
)

// approvalHeader tells the upstream which approval a call runs under. It is the same
// for every attempt under one approval, so an upstream can use it to refuse a second
// one. The standard name Idempotency-Key is avoided on purpose: Go's HTTP transport
// repeats a POST by itself when it sees that header.
const approvalHeader = "X-AgentOS-Approval-Id"

// progress describes what to do with the progress notifications of one request.
type progress struct {
	token json.RawMessage       // the caller's token, or nil if it wants no progress
	relay func(json.RawMessage) // delivers a notification to the caller, or nil
}

// rpcMessage is any JSON-RPC message an upstream may send in a stream.
type rpcMessage struct {
	JSONRPCResponse
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// proxyToUpstream sends one request. sent is false only if the request certainly did
// not leave the gateway. If sent is true and err is not nil, the outcome is unknown.
func (g *Gateway) proxyToUpstream(upstream *UpstreamConfig, req *JSONRPCRequest, approvalID string, p progress) (resp *JSONRPCResponse, sent bool, err error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, false, err
	}
	httpReq, err := http.NewRequest(http.MethodPost, upstream.URL, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if approvalID != "" {
		httpReq.Header.Set(approvalHeader, approvalID)
	}
	// Without a connection nothing can have been sent. With one, assume the worst.
	var connected atomic.Bool
	httpReq = httpReq.WithContext(httptrace.WithClientTrace(httpReq.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}))

	httpResp, err := g.client.Do(httpReq)
	if err != nil {
		return nil, connected.Load(), err
	}
	defer httpResp.Body.Close()

	limited := &io.LimitedReader{R: httpResp.Body, N: maxResponseBytes}
	mediaType, _, _ := mime.ParseMediaType(httpResp.Header.Get("Content-Type"))
	if mediaType == "text/event-stream" {
		resp, err = readStream(limited, req.ID, p)
	} else {
		resp, err = readSingle(limited)
	}
	if err != nil {
		if limited.N <= 0 {
			err = errors.New("response is too large")
		}
		return nil, true, err
	}
	resp.JSONRPC, resp.ID = "2.0", req.ID // the reply belongs to this request, whatever ID it carries
	return resp, true, nil
}

func readSingle(r io.Reader) (*JSONRPCResponse, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var resp JSONRPCResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if resp.Result == nil && resp.Error == nil {
		return nil, errors.New("the reply has neither a result nor an error")
	}
	return &resp, nil
}

// readStream reads server-sent events up to the response to the request with this ID.
// Of the notifications before it, only progress for this request's own token is
// relayed. Each request has its own stream, so callers that happen to choose the same
// token do not see each other's progress.
func readStream(r io.Reader, id json.RawMessage, p progress) (*JSONRPCResponse, error) {
	in := bufio.NewReader(r)
	var data []string
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("the stream ended without a response")
			}
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(value, " "))
			continue
		}
		if line != "" || len(data) == 0 {
			continue // another field, a comment, or an event without data
		}
		var msg rpcMessage
		err = json.Unmarshal([]byte(strings.Join(data, "\n")), &msg)
		data = nil
		switch {
		case err != nil:
			return nil, fmt.Errorf("unreadable event: %w", err)
		case msg.Method == "notifications/progress":
			if p.relay != nil && p.token != nil && sameJSON(progressToken(msg.Params), p.token) {
				p.relay(msg.Params)
			}
		case msg.Method == "" && sameJSON(msg.ID, id) && (msg.Result != nil || msg.Error != nil):
			return &msg.JSONRPCResponse, nil
		}
	}
}

func progressToken(params json.RawMessage) json.RawMessage {
	var p struct {
		Token json.RawMessage `json:"progressToken"`
	}
	_ = json.Unmarshal(params, &p) // on failure the token is empty and matches nothing
	return p.Token
}

// sameJSON compares two strings or integers. "1" and 1 are different.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	for raw, out := range map[*json.RawMessage]*any{&a: &x, &b: &y} {
		dec := json.NewDecoder(bytes.NewReader(*raw))
		dec.UseNumber()
		if dec.Decode(out) != nil {
			return false
		}
	}
	switch x.(type) {
	case string, json.Number:
		return x == y
	default:
		return false
	}
}

// parseMeta checks a request's _meta and returns its progress token, or nil.
func parseMeta(raw json.RawMessage) (map[string]json.RawMessage, json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil, nil
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, nil, errors.New("_meta must be an object")
	}
	token, ok := meta["progressToken"]
	if !ok || string(token) == "null" {
		delete(meta, "progressToken")
		return meta, nil, nil
	}
	isString := token[0] == '"'
	isInteger := (token[0] == '-' || token[0] >= '0' && token[0] <= '9') && !bytes.ContainsAny(token, ".eE")
	if !isString && !isInteger {
		return nil, nil, errors.New("progressToken must be a string or an integer")
	}
	return meta, token, nil
}
