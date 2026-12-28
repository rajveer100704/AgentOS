package mcpgw

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/approval"
	"github.com/saivedant169/AegisFlow/internal/envelope"
	"github.com/saivedant169/AegisFlow/internal/evidence"
	"github.com/saivedant169/AegisFlow/internal/toolpolicy"
)

// Invariant: one approval leads to at most one execution, and is not lost if the call
// certainly never left the gateway.

var alice = identity{"a", "alice"}

type lab struct {
	t  *testing.T
	gw *Gateway
	q  *approval.Queue
	ev *evidence.SessionChain
	id string // the approval
}

// newLab has one approved call of tool "x.write" waiting to be made.
func newLab(t *testing.T, url string) *lab {
	t.Helper()
	l := &lab{t: t, q: approval.NewQueue(10), ev: evidence.NewSessionChain("lab")}
	var upstreams []UpstreamConfig
	if url != "" {
		upstreams = []UpstreamConfig{{Name: "u", URL: url, Tools: []string{"*"}, Capabilities: map[string]envelope.Capability{"x.write": envelope.CapWrite}}}
	}
	l.gw = NewGateway(toolpolicy.NewEngine(nil, "review"), l.ev, l.q, upstreams)
	wantCode(t, "request", l.call(), codeApprovalRequired)
	l.id = l.q.Pending()[0].ID
	if _, err := l.q.Approve(l.id, "carol", "ok"); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *lab) call() JSONRPCResponse { return callAs(l.gw, alice, "x.write") }

func (l *lab) wantStatus(status string) {
	l.t.Helper()
	item, err := l.q.Get(l.id)
	if err != nil || item.Status != status {
		l.t.Fatalf("approval: want %s, got %+v, %v", status, item, err)
	}
}

func okServer(count *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}
}

func TestApprovalSurvivesAnUnreachableUpstream(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	l := newLab(t, "http://"+addr)
	for range 2 {
		wantCode(t, "upstream down", l.call(), codeUpstream)
		l.wantStatus(approval.StatusApproved)
	}
	last := l.ev.Records()[l.ev.Count()-1].Envelope
	if !strings.Contains(last.Justification, "was not sent") {
		t.Fatalf("the evidence must say that nothing was sent: %q", last.Justification)
	}

	if ln, err = net.Listen("tcp", addr); err != nil {
		t.Skipf("the port was taken meanwhile: %v", err)
	}
	var executed atomic.Int32
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: okServer(&executed), ReadHeaderTimeout: time.Minute}}
	srv.Start()
	defer srv.Close()
	wantCode(t, "retry", l.call(), 0)
	l.wantStatus(approval.StatusConsumed)
	wantCode(t, "replay", l.call(), codeApprovalRequired)
	if executed.Load() != 1 {
		t.Fatalf("executed %d times", executed.Load())
	}
}

func TestApprovalSurvivesFailuresBeforeForwarding(t *testing.T) {
	l := newLab(t, "")
	wantCode(t, "no upstream", l.call(), codeNoUpstream)
	l.wantStatus(approval.StatusApproved)

	var executed atomic.Int32
	srv := httptest.NewServer(okServer(&executed))
	defer srv.Close()
	l = newLab(t, srv.URL)
	l.gw.evidence = failingRecorder{}
	wantCode(t, "evidence failure", l.call(), codeUnavailable)
	l.wantStatus(approval.StatusApproved)
	if executed.Load() != 0 {
		t.Fatal("a call that was not recorded must not run")
	}
	l.gw.evidence = l.ev
	wantCode(t, "after recovery", l.call(), 0)
}

type failingRecorder struct{}

func (failingRecorder) Record(*envelope.ActionEnvelope) (*evidence.Record, error) {
	return nil, errors.New("disk full")
}

// The upstream carried out the action, but its answer is lost. Trying again under the
// same approval could carry it out twice.
func TestLostResponseSpendsTheApproval(t *testing.T) {
	for name, after := range map[string]func(http.ResponseWriter, chan struct{}){
		"connection cut": func(w http.ResponseWriter, _ chan struct{}) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		},
		"timeout":    func(_ http.ResponseWriter, stop chan struct{}) { <-stop },
		"not JSON":   func(w http.ResponseWriter, _ chan struct{}) { w.Write([]byte("<html>")) },
		"no outcome": func(w http.ResponseWriter, _ chan struct{}) { w.Write([]byte(`{"jsonrpc":"2.0","id":1}`)) },
		"stream cut": func(w http.ResponseWriter, _ chan struct{}) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte(": hello\n\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var executed atomic.Int32
			stop := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				executed.Add(1)
				after(w, stop)
			}))
			defer srv.Close()
			defer close(stop)
			l := newLab(t, srv.URL)
			l.gw.client.Timeout = 300 * time.Millisecond

			resp := l.call()
			wantCode(t, "first", resp, codeOutcomeUnknown)
			if !strings.Contains(resp.Error.Message, "outcome is unknown") {
				t.Fatalf("message: %s", resp.Error.Message)
			}
			l.wantStatus(approval.StatusIndeterminate)
			wantCode(t, "retry", l.call(), codeApprovalRequired)
			if executed.Load() != 1 {
				t.Fatalf("executed %d times under one approval", executed.Load())
			}
		})
	}
}

func TestAnErrorReplyUsesUpTheApproval(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(approvalHeader) == "" {
			t.Error("the upstream must be told the approval ID")
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32050,"message":"failed half way"}}`))
	}))
	defer srv.Close()
	l := newLab(t, srv.URL)
	wantCode(t, "error reply", l.call(), -32050)
	l.wantStatus(approval.StatusConsumed)
}

func TestConcurrentDispatchRunsAnApprovedCallOnce(t *testing.T) {
	const others = 40
	var executed atomic.Int32
	arrived, finish := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		executed.Add(1)
		close(arrived)
		<-finish
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer srv.Close()
	l := newLab(t, srv.URL)

	first := make(chan JSONRPCResponse, 1)
	go func() { first <- l.call() }()
	<-arrived // the first call is now at the upstream

	var wg sync.WaitGroup
	for range others {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp := l.call(); resp.Error == nil || resp.Error.Code != codeInFlight {
				t.Errorf("want code %d while in flight, got %+v", codeInFlight, resp.Error)
			}
		}()
	}
	wg.Wait()
	close(finish)
	wantCode(t, "first", <-first, 0)
	if executed.Load() != 1 || len(l.q.Pending()) != 0 {
		t.Fatalf("executed %d times, %d requests pending", executed.Load(), len(l.q.Pending()))
	}
	l.wantStatus(approval.StatusConsumed)
}

// Reviewers may list a request at any moment, also right when it appears. Run with -race.
func TestReviewersSeeACompleteRequest(t *testing.T) {
	const calls = 200
	q, ev := approval.NewQueue(calls), evidence.NewSessionChain("s")
	gw := NewGateway(toolpolicy.NewEngine(nil, "review"), ev, q, nil)
	done := make(chan struct{})
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		for {
			for _, item := range q.Pending() {
				if _, err := json.Marshal(item); err != nil || item.Envelope.EvidenceHash == "" {
					t.Errorf("incomplete request: %+v, %v", item.Envelope, err)
					return
				}
			}
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	for i := range calls {
		wantCode(t, "request", callAs(gw, alice, "tool-"+strconv.Itoa(i)), codeApprovalRequired)
	}
	close(done)
	reader.Wait()
}

func TestNoRequestWithoutEvidence(t *testing.T) {
	q := approval.NewQueue(5)
	gw := NewGateway(toolpolicy.NewEngine(nil, "review"), failingRecorder{}, q, nil)
	wantCode(t, "evidence failure", callAs(gw, alice, "x"), codeUnavailable)
	if n := len(q.Pending()); n != 0 {
		t.Fatalf("%d requests without evidence", n)
	}
}

// --- progress tokens ---

func TestProgressTokenReachesTheUpstream(t *testing.T) {
	for _, approved := range []bool{false, true} {
		for token, want := range map[string]string{
			`{"progressToken":"abc"}`:            `{"progressToken":"abc"}`,
			`{"progressToken":0}`:                `{"progressToken":0}`,
			`{"progressToken":9007199254740993}`: `{"progressToken":9007199254740993}`,
			`{"progressToken":null}`:             ``,
			`{}`:                                 ``,
			`null`:                               ``,
			``:                                   ``,
		} {
			var got json.RawMessage
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var rpc struct {
					Params struct {
						Meta json.RawMessage `json:"_meta"`
					} `json:"params"`
				}
				json.NewDecoder(r.Body).Decode(&rpc)
				got = rpc.Params.Meta
				w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
			}))
			l := newLab(t, srv.URL)
			if !approved {
				l.gw.policyEngine = toolpolicy.NewEngine(nil, "allow")
			}
			params := `{"name":"x.write"}`
			if token != "" {
				params = `{"name":"x.write","_meta":` + token + `}`
			}
			wantCode(t, params, l.gw.processToolCall(alice, "s", &JSONRPCRequest{ID: []byte(`1`), Params: []byte(params)}, nil), 0)
			if string(got) != want {
				t.Errorf("approved=%v %s: upstream got _meta %s, want %s", approved, params, got, want)
			}
			srv.Close()
		}
	}
}

func TestApprovedCallForwardsOnlyTheTokenFromMeta(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc JSONRPCRequest
		json.NewDecoder(r.Body).Decode(&rpc)
		got = string(rpc.Params)
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer srv.Close()
	l := newLab(t, srv.URL)
	resp := l.gw.processToolCall(alice, "s", &JSONRPCRequest{ID: []byte(`1`),
		Params: []byte(`{"name":"x.write","_meta":{"progressToken":"p","force":true}}`)}, nil)
	wantCode(t, "approved call", resp, 0)
	if got != `{"name":"x.write","arguments":{},"_meta":{"progressToken":"p"}}` {
		t.Fatalf("the reviewer never saw the rest of _meta, but the upstream got %s", got)
	}
}

func TestInvalidProgressTokenIsRejected(t *testing.T) {
	gw := NewGateway(toolpolicy.NewEngine(nil, "allow"), nil, nil, nil)
	for _, meta := range []string{`{"progressToken":{}}`, `{"progressToken":[1]}`, `{"progressToken":1.5}`, `{"progressToken":true}`, `[]`, `"x"`} {
		resp := gw.processToolCall(alice, "s", &JSONRPCRequest{ID: []byte(`1`), Params: []byte(`{"name":"t","_meta":` + meta + `}`)}, nil)
		wantCode(t, meta, resp, -32602)
	}
}

// Two callers in different tenants use the same request ID and the same token at the
// same time. The upstream also misbehaves and mixes in other tokens and IDs.
func TestProgressGoesOnlyToTheRequestItBelongsTo(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	r := newRig(t, 10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var rpc struct {
			ID     json.RawMessage
			Params struct{ Arguments struct{ Who string } }
		}
		json.NewDecoder(req.Body).Decode(&rpc)
		both.Done()
		both.Wait() // both requests are open at once
		who := rpc.Params.Arguments.Who
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		event := func(s string) { w.Write([]byte("event: message\r\ndata: " + s + "\r\n\r\n")) }
		event(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"message":"stray"}}`)
		event(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"1","progress":1,"message":"` + who + `"}}`)
		event(`{"jsonrpc":"2.0","method":"notifications/message","params":{"data":"stray"}}`)
		event(`{"jsonrpc":"2.0","id":999,"result":{"who":"stray"}}`)
		event(`{"jsonrpc":"2.0","id":` + string(rpc.ID) + `,"result":{"who":"` + who + `"}}`)
	}))
	defer upstream.Close()
	r.gateway.upstreams[0].URL = upstream.URL

	var wg sync.WaitGroup
	for _, key := range []string{"alice-key", "other-alice-key"} {
		stream, path := r.openSSE(key)
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.post(path, key, `{"name":"repo.create_branch","arguments":{"who":"`+key+`"},"_meta":{"progressToken":"1"}}`).Body.Close()
			events := newEventReader(stream)
			note, final := events.next(t), events.next(t)
			if !strings.Contains(note, "notifications/progress") || !strings.Contains(note, `"message":"`+key+`"`) || !strings.Contains(note, `"progressToken":"1"`) {
				t.Errorf("%s: wrong progress event: %s", key, note)
			}
			if !strings.Contains(final, `"who":"`+key+`"`) || !strings.Contains(final, `"id":7`) {
				t.Errorf("%s: wrong response: %s", key, final)
			}
		}()
	}
	wg.Wait()
}
