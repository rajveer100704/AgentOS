package approval

import (
	"fmt"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// AdminAdapter bridges the Queue to the admin API. Every read and decision takes the
// caller and covers only items of tenants that the caller may access.
type AdminAdapter struct {
	queue *Queue
}

func NewAdminAdapter(q *Queue) *AdminAdapter {
	return &AdminAdapter{queue: q}
}

func visible(caller authz.Caller, items []*ApprovalItem) []*ApprovalItem {
	result := []*ApprovalItem{}
	for _, item := range items {
		if caller.CanAccess(item.Envelope.Actor.TenantID) {
			result = append(result, item)
		}
	}
	return result
}

func (a *AdminAdapter) Pending(caller authz.Caller) interface{} {
	return visible(caller, a.queue.Pending())
}

func (a *AdminAdapter) History(caller authz.Caller, limit int) interface{} {
	// Filter before applying the limit, so that other tenants' activity neither
	// hides the caller's items nor shows through their number.
	return last(visible(caller, a.queue.History(0)), limit)
}

func (a *AdminAdapter) Get(caller authz.Caller, id string) (interface{}, error) {
	return a.queue.GetAs(caller, id)
}

func (a *AdminAdapter) Approve(caller authz.Caller, id, comment string) (interface{}, error) {
	return a.queue.ApproveAs(caller, id, comment)
}

func (a *AdminAdapter) Deny(caller authz.Caller, id, comment string) (interface{}, error) {
	return a.queue.DenyAs(caller, id, comment)
}

func (a *AdminAdapter) Submit(env interface{}) (string, error) {
	e, ok := env.(*envelope.ActionEnvelope)
	if !ok {
		return "", fmt.Errorf("cannot submit a %T for approval", env)
	}
	return a.queue.Submit(e)
}
