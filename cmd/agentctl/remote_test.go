package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerErrorIsNotReplacedByALocalDecision(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusConflict, http.StatusForbidden, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			w.Write([]byte(`{"error":{"type":"approval_unavailable","message":"was not queued"}}`))
		}))
		result, err := evaluateTestAction(srv.URL, "git", "merge_x", "t", "deploy", nil)
		if err == nil || result != nil || !strings.Contains(err.Error(), "was not queued") {
			t.Errorf("status %d: got %+v, %v", status, result, err)
		}
		srv.Close()
		result, err = evaluateTestAction(srv.URL, "git", "merge_x", "t", "deploy", nil)
		if err != nil || !result.Local {
			t.Errorf("without a server the evaluation is local: %+v, %v", result, err)
		}
	}
}

func TestAPIKeyIsSentButNotToARedirectTarget(t *testing.T) {
	t.Setenv("AGENTOS_API_KEY", "my-key")
	leaked := "unset"
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked = r.Header.Get("X-API-Key") }))
	defer other.Close()
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Get("X-API-Key")
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer srv.Close()
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if sent != "my-key" || leaked != "" {
		t.Fatalf("server got %q, redirect target got %q", sent, leaked)
	}
}
