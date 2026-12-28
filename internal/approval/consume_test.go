package approval

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/envelope"
)

func approvedQueue(t *testing.T) *Queue {
	t.Helper()
	q := NewQueue(100)
	id, err := q.Submit(testEnv("github.create_pr"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Approve(id, "reviewer", "ok"); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestConsumeExactMatchSucceedsOnce(t *testing.T) {
	q := approvedQueue(t)
	retry := testEnv("github.create_pr")
	retry.ID = "a-new-attempt"
	item, err := q.Consume(retry)
	if err != nil || item.Status != StatusConsumed || item.ConsumedAt == nil {
		t.Fatalf("exact match should be consumed, got %+v, %v", item, err)
	}
	if got := q.History(1)[0].Status; got != StatusConsumed {
		t.Fatalf("history should show the approval as consumed, got %s", got)
	}
	if _, err := q.Consume(retry); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("replay must fail, got %v", err)
	}
}

func TestConsumeRejectsAnyDifference(t *testing.T) {
	changes := map[string]func(*envelope.ActionEnvelope){
		"tool":      func(e *envelope.ActionEnvelope) { e.Tool = "github.delete_repo" },
		"target":    func(e *envelope.ActionEnvelope) { e.Target = "repo/other" },
		"tenant":    func(e *envelope.ActionEnvelope) { e.Actor.TenantID = "t2" },
		"principal": func(e *envelope.ActionEnvelope) { e.Actor.ID = "agent-2" },
		"session":   func(e *envelope.ActionEnvelope) { e.Actor.SessionID = "s2" },
		"arguments": func(e *envelope.ActionEnvelope) { e.Parameters = map[string]any{"force": true} },
	}
	for name, change := range changes {
		q := approvedQueue(t)
		env := testEnv("github.create_pr")
		change(env)
		if _, err := q.Consume(env); !errors.Is(err, ErrNotApproved) {
			t.Errorf("different %s must be denied, got %v", name, err)
		}
		// The failed attempt must not burn the real approval.
		if _, err := q.Consume(testEnv("github.create_pr")); err != nil {
			t.Errorf("%s: the approval should still be usable: %v", name, err)
		}
	}
}

func TestConsumeRequiresIdentity(t *testing.T) {
	for _, actor := range []envelope.ActorInfo{{ID: "agent-1"}, {TenantID: "t1"}, {}} {
		env := testEnv("github.create_pr")
		env.Actor = actor
		q := NewQueue(1)
		id, _ := q.Submit(env)
		q.Approve(id, "reviewer", "ok")
		if _, err := q.Consume(env); !errors.Is(err, envelope.ErrNoIdentity) {
			t.Errorf("actor %+v must be refused, got %v", actor, err)
		}
	}
}

func TestConsumeRejectsPendingDeniedAndExpired(t *testing.T) {
	env := testEnv("github.create_pr")

	q := NewQueue(1)
	id, _ := q.Submit(env)
	if _, err := q.Consume(env); !errors.Is(err, ErrNotApproved) {
		t.Errorf("pending must not count as approved: %v", err)
	}
	q.Deny(id, "reviewer", "no")
	if _, err := q.Consume(env); !errors.Is(err, ErrNotApproved) {
		t.Errorf("denied must not count as approved: %v", err)
	}

	q = NewQueue(1)
	q.Timeout = 50 * time.Millisecond
	id, _ = q.Submit(env)
	if _, err := q.Approve(id, "reviewer", "ok"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if _, err := q.Consume(env); !errors.Is(err, ErrNotApproved) {
		t.Errorf("expired approval must be denied: %v", err)
	}
	id, _ = q.Submit(env)
	time.Sleep(60 * time.Millisecond)
	if _, err := q.Approve(id, "reviewer", "late"); err == nil {
		t.Error("an expired request must not be approvable, even before cleanup runs")
	}
}

func TestConsumeIsAtomic(t *testing.T) {
	q := approvedQueue(t)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := q.Consume(testEnv("github.create_pr")); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("exactly one caller may use an approval, got %d", wins.Load())
	}
}

func TestApproveGuards(t *testing.T) {
	q := NewQueue(2)
	env := testEnv("github.create_pr")
	id, _ := q.Submit(env)
	if _, err := q.Approve(id, env.Actor.ID, "me"); !errors.Is(err, ErrSelfApproval) {
		t.Errorf("self-approval must be refused, got %v", err)
	}
	item, _ := q.Get(id)
	item.Envelope.Target = "repo/swapped"
	if _, err := q.Approve(id, "reviewer", "ok"); err == nil {
		t.Error("an action that changed after submission must not be approvable")
	}
}

func TestSubmitOnceReusesPendingAndReportsFullQueue(t *testing.T) {
	q := NewQueue(1)
	first, err := q.SubmitOnce(testEnv("a"))
	if err != nil {
		t.Fatal(err)
	}
	retry := testEnv("a")
	retry.ID = "retry"
	if again, err := q.SubmitOnce(retry); err != nil || again != first {
		t.Errorf("a retry should reuse %s, got %s, %v", first, again, err)
	}
	if id, err := q.SubmitOnce(testEnv("b")); !errors.Is(err, ErrQueueFull) || id != "" {
		t.Errorf("a full queue must be reported, got %q, %v", id, err)
	}
}

func TestAdminAdapterRejectsUnknownSubmission(t *testing.T) {
	if _, err := NewAdminAdapter(NewQueue(1)).Submit("not an envelope"); err == nil {
		t.Fatal("an unusable submission must not look queued")
	}
}
