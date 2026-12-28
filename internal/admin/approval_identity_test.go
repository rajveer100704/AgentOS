package admin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/saivedant169/AegisFlow/internal/config"
	"github.com/saivedant169/AegisFlow/internal/envelope"
)

type fullApprovalProvider struct{ stubApprovalProvider }

func (*fullApprovalProvider) Submit(interface{}) (string, error) {
	return "", errors.New("queue is full")
}

func TestReviewerComesFromTheAuthenticatedKey(t *testing.T) {
	server := newFullAdminServer()
	server.cfg.Tenants = append(server.cfg.Tenants, config.TenantConfig{ID: "ops", APIKeys: []config.APIKeyEntry{
		{Key: "carol-key", Role: "operator", Principal: "carol"}}})
	req := httptest.NewRequest(http.MethodPost, "/admin/v1/approvals/appr-1/approve", strings.NewReader(`{"reviewer":"mallory"}`))
	req.Header.Set("X-API-Key", "carol-key")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reviewer":"carol"`) {
		t.Fatalf("the key's principal must win over the request body: %d %s", w.Code, w.Body.String())
	}
}

func TestTestActionReportsUnqueuedApproval(t *testing.T) {
	server := newFullAdminServer()
	server.approvalProvider = &fullApprovalProvider{}
	server.toolPolicyProvider = reviewEverything{}
	w := httptest.NewRecorder()
	server.handleTestAction(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"protocol":"git","tool":"t","target":"x"}`)))
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), `"approval_id"`) {
		t.Fatalf("a request that was not queued must not look pending: %d %s", w.Code, w.Body.String())
	}
}

type reviewEverything struct{}

func (reviewEverything) Evaluate(*envelope.ActionEnvelope) string               { return "review" }
func (reviewEverything) EvaluateWithTrace(*envelope.ActionEnvelope) interface{} { return nil }
