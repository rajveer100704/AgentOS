package mcpgw

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Invariant: a session belongs to the one client that opened it, even if that client
// is anonymous.

type eventReader struct{ data chan string }

func newEventReader(stream *http.Response) *eventReader {
	e := &eventReader{data: make(chan string, 16)}
	go func() {
		defer close(e.data)
		scanner := bufio.NewScanner(stream.Body)
		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				e.data <- data
			}
		}
	}()
	return e
}

func (e *eventReader) next(t *testing.T) string {
	select {
	case data := <-e.data:
		return data
	case <-time.After(5 * time.Second):
		t.Error("timed out waiting for an event")
		return ""
	}
}

func TestSessionsWithoutAPrincipalAreIsolated(t *testing.T) {
	const read = `{"name":"repo.get_file","arguments":{}}`
	for _, key := range []string{"", "shared-key"} { // anonymous, and a key that several people hold
		r := newRig(t, 10)
		first, firstPath := r.openSSE(key)
		second, secondPath := r.openSSE(key)
		firstToken, secondToken := first.Header.Get(sessionTokenHeader), second.Header.Get(sessionTokenHeader)
		if len(firstToken) < 32 || firstToken == secondToken {
			t.Fatalf("key %q: each session needs its own token", key)
		}
		if strings.Contains(firstPath, firstToken) {
			t.Fatal("the token must not be part of the URL")
		}
		for name, token := range map[string]string{
			"no token": "", "another session's token": secondToken, "the session ID": strings.TrimPrefix(firstPath, "/mcp/session/"),
		} {
			resp := r.postWithToken(firstPath, key, token, read)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("key %q, %s: got %d", key, name, resp.StatusCode)
			}
		}
		// Presenting the right token as somebody else does not help either.
		resp := r.postWithToken(firstPath, "alice-key", firstToken, read)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("key %q: another identity with the token got %d", key, resp.StatusCode)
		}

		// The owner of the second session gets its own answer, and the first sees nothing.
		r.postWithToken(secondPath, key, secondToken, read).Body.Close()
		if got := newEventReader(second).next(t); !strings.Contains(got, `"ok":true`) {
			t.Errorf("key %q: the owner got %q", key, got)
		}
		select {
		case leaked := <-newEventReader(first).data:
			t.Errorf("key %q: an event leaked into another session: %s", key, leaked)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Neither a session ID nor Last-Event-ID lets a new connection attach to an existing
// session, so there is nothing to replay to a stranger.
func TestReconnectingNeverAttachesToAnExistingSession(t *testing.T) {
	r := newRig(t, 10)
	_, victim := r.openSSE("")
	id := strings.TrimPrefix(victim, "/mcp/session/")
	req, _ := http.NewRequest(http.MethodGet, r.srv.URL+"/sse?session="+id, nil)
	req.Header.Set("Last-Event-ID", id)
	req.Header.Set("Mcp-Session-Id", id)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if path := readEndpointEvent(t, stream); path == victim {
		t.Fatal("the new connection took over an existing session")
	}
	for _, path := range []string{victim, "/sse/" + id} {
		resp, err := http.Get(r.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("Content-Type") == "text/event-stream" {
			t.Fatalf("GET %s opened a stream", path)
		}
	}
}

func TestAPrincipalNeedsNoSessionToken(t *testing.T) {
	r := newRig(t, 10)
	stream, _ := r.openSSE("alice-key")
	if token := stream.Header.Get(sessionTokenHeader); token != "" {
		t.Fatal("a session bound to a principal has no token")
	}
}

func TestUnnamedCallersCannotUseUpAllSessions(t *testing.T) {
	m := NewSSEManager()
	for range maxUnnamedSessions {
		if _, _, err := m.open(identity{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := m.open(identity{tenant: "a"}); err == nil {
		t.Fatal("the limit for callers without a principal does not hold")
	}
	for range maxSessions - maxUnnamedSessions {
		if _, _, err := m.open(alice); err != nil {
			t.Fatal("anonymous callers must not lock out a named one")
		}
	}
	if _, _, err := m.open(alice); err == nil {
		t.Fatal("the total limit does not hold")
	}
}
