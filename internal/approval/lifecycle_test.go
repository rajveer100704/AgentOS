package approval

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// Invariants: at most one live approval per action; an existing approval is never
// overwritten; each approval authorizes at most one execution, however callers race.

func attempt(tool, id string) *envelope.ActionEnvelope {
	env := testEnv(tool)
	env.ID = id
	return env
}

// authorize does what a gateway does for one attempt.
func authorize(q *Queue, env *envelope.ActionEnvelope) (*Reservation, string, error) {
	r, id, err := q.Reserve(env)
	if r != nil || id != "" || err != nil {
		return r, id, err
	}
	id, err = q.SubmitOnce(env)
	return nil, id, err
}

func mustReserve(t *testing.T, q *Queue, env *envelope.ActionEnvelope) *Reservation {
	t.Helper()
	r, _, err := authorize(q, env)
	if err != nil || r == nil {
		t.Fatalf("no reservation: %v", err)
	}
	return r
}

func wantStatus(t *testing.T, q *Queue, id, status string) *ApprovalItem {
	t.Helper()
	item, err := q.Get(id)
	if err != nil || item.Status != status {
		t.Fatalf("want %s, got %+v, %v", status, item, err)
	}
	return item
}

func TestReservationTransitions(t *testing.T) {
	id := testEnv("github.create_pr").ID
	for name, tc := range map[string]struct {
		finish   func(*Reservation)
		status   string
		reusable bool
	}{
		"commit":  {(*Reservation).Commit, StatusConsumed, false},
		"release": {(*Reservation).Release, StatusApproved, true},
		"abandon": {(*Reservation).Abandon, StatusIndeterminate, false},
	} {
		q := approvedQueue(t)
		r := mustReserve(t, q, attempt("github.create_pr", "retry-1"))
		wantStatus(t, q, id, StatusReserved)
		if other, pending, err := authorize(q, attempt("github.create_pr", "retry-2")); !errors.Is(err, ErrInFlight) || other != nil || pending != id {
			t.Fatalf("%s: a second attempt while reserved got %v, %q, %v", name, other, pending, err)
		}
		if _, err := q.Consume(attempt("github.create_pr", "retry-2")); !errors.Is(err, ErrNotApproved) {
			t.Fatalf("%s: Consume bypassed the reservation: %v", name, err)
		}
		tc.finish(r)
		// Only the first outcome counts.
		r.Release()
		r.Commit()
		r.Abandon()
		item := wantStatus(t, q, id, tc.status)
		if item.Reviewer != "reviewer" || len(q.History(0)) != 1 {
			t.Fatalf("%s: the audit trail changed: %+v", name, q.History(0))
		}
		again, pending, err := authorize(q, attempt("github.create_pr", "retry-3"))
		if err != nil || (again != nil) != tc.reusable || (pending == "retry-3") == tc.reusable {
			t.Fatalf("%s: next attempt got %v, %q, %v", name, again, pending, err)
		}
	}
}

func TestStaleReservationCannotAffectItsSuccessor(t *testing.T) {
	q := approvedQueue(t)
	first := mustReserve(t, q, testEnv("github.create_pr"))
	first.Release()
	second := mustReserve(t, q, testEnv("github.create_pr"))
	first.Release() // must not free what second holds
	if _, _, err := authorize(q, testEnv("github.create_pr")); !errors.Is(err, ErrInFlight) {
		t.Fatalf("got %v", err)
	}
	second.Commit()
	first.Release()
	wantStatus(t, q, second.Item().ID, StatusConsumed)
}

func TestReleaseDoesNotOutliveTheExpiry(t *testing.T) {
	q := NewQueue(5)
	q.Timeout = 40 * time.Millisecond
	id, _ := q.Submit(testEnv("a"))
	q.Approve(id, "reviewer", "ok")
	r := mustReserve(t, q, testEnv("a"))
	time.Sleep(50 * time.Millisecond)
	r.Release()
	if again, pending, _ := authorize(q, attempt("a", "later")); again != nil || pending != "later" {
		t.Fatalf("an expired approval was used again: %v, %q", again, pending)
	}
	wantStatus(t, q, id, StatusExpired)
}

func TestLostReservationIsSpentAfterItsLease(t *testing.T) {
	q := approvedQueue(t)
	r := mustReserve(t, q, testEnv("github.create_pr"))
	if n := q.CleanupExpired(); n != 0 {
		t.Fatalf("a fresh reservation was cleaned up: %d", n)
	}
	q.mu.Lock()
	old := time.Now().Add(-reservationLease)
	r.item.ReservedAt = &old
	q.mu.Unlock()
	q.CleanupExpired()
	wantStatus(t, q, r.Item().ID, StatusIndeterminate)
	r.Release() // the holder comes back late
	wantStatus(t, q, r.Item().ID, StatusIndeterminate)
}

// A retry that arrives while the reviewer decides must either use the approval or see
// the pending request. It must never open a second request.
func TestRetryRacingWithApproval(t *testing.T) {
	for round := range 200 {
		q := NewQueue(50)
		id, _ := q.Submit(testEnv("a"))
		var reserved atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for j := range 10 {
					r, pending, err := authorize(q, attempt("a", fmt.Sprintf("%d-%d", i, j)))
					switch {
					case r != nil:
						reserved.Add(1) // kept, so that the approval stays in flight
					case errors.Is(err, ErrInFlight):
					case err != nil || pending != id:
						t.Errorf("round %d: second request %q, %v", round, pending, err)
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := q.Approve(id, "reviewer", "ok"); err != nil {
				t.Error(err)
			}
		}()
		close(start)
		wg.Wait()
		if n := reserved.Load(); n > 1 {
			t.Fatalf("round %d: reserved %d times", round, n)
		}
		if n := len(q.Pending()); n != 0 {
			t.Fatalf("round %d: %d requests are still pending", round, n)
		}
	}
}

func TestConcurrentRetriesWithFailuresExecuteOnce(t *testing.T) {
	q := approvedQueue(t)
	var executed, running atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for try := 0; try < 200 && executed.Load() == 0; try++ {
				r, _, err := authorize(q, testEnv("github.create_pr"))
				if err != nil || r == nil {
					continue
				}
				if running.Add(1) != 1 {
					t.Error("two attempts hold the same approval")
				}
				fails := (i+try)%3 != 0
				if !fails {
					executed.Add(1)
				}
				running.Add(-1)
				if fails {
					r.Release()
				} else {
					r.Commit()
				}
			}
		}()
	}
	wg.Wait()
	if executed.Load() != 1 {
		t.Fatalf("executed %d times", executed.Load())
	}
}

// --- duplicates ---

func TestDuplicatesDoNotTouchTheExistingApproval(t *testing.T) {
	id := testEnv("a").ID
	advance := map[string]func(*Queue){
		StatusPending:  func(*Queue) {},
		StatusApproved: func(q *Queue) { q.Approve(id, "reviewer", "ok") },
		StatusReserved: func(q *Queue) {
			q.Approve(id, "reviewer", "ok")
			authorize(q, testEnv("a"))
		},
		StatusDenied: func(q *Queue) { q.Deny(id, "reviewer", "no") },
		StatusConsumed: func(q *Queue) {
			q.Approve(id, "reviewer", "ok")
			q.Consume(testEnv("a"))
		},
	}
	for status, step := range advance {
		q := NewQueue(10)
		if _, err := q.Submit(testEnv("a")); err != nil {
			t.Fatal(err)
		}
		step(q)
		before := *wantStatus(t, q, id, status)

		// The same ID for a harmless-looking or a different action.
		for _, tool := range []string{"a", "other"} {
			var duplicate *DuplicateError
			if got, err := q.Submit(attempt(tool, id)); !errors.As(err, &duplicate) || duplicate.ExistingID != id || got != "" {
				t.Errorf("%s: reusing the ID for %q got %q, %v", status, tool, got, err)
			}
		}
		// A new ID for the same action is a duplicate as long as the first one is live.
		_, err := q.Submit(attempt("a", "new-id"))
		live := status == StatusPending || status == StatusApproved || status == StatusReserved
		if errors.Is(err, ErrDuplicate) != live {
			t.Errorf("%s: same action again: %v", status, err)
		}
		if after := *wantStatus(t, q, id, status); after != before {
			t.Errorf("%s: the approval changed:\n%+v\n%+v", status, before, after)
		}
	}
}

func TestConcurrentDuplicateSubmissions(t *testing.T) {
	for name, id := range map[string]func(int) string{
		"same ID":      func(int) string { return "same" },
		"different ID": func(i int) string { return fmt.Sprint("id-", i) },
	} {
		q := NewQueue(100)
		var created, refused atomic.Int32
		var wg sync.WaitGroup
		for i := range 64 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				switch _, err := q.Submit(attempt("a", id(i))); {
				case err == nil:
					created.Add(1)
				case errors.Is(err, ErrDuplicate):
					refused.Add(1)
				default:
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if created.Load() != 1 || refused.Load() != 63 || len(q.Pending()) != 1 {
			t.Fatalf("%s: %d created, %d refused, %d pending", name, created.Load(), refused.Load(), len(q.Pending()))
		}
	}
}

func TestApprovalsInUseCountAgainstTheLimit(t *testing.T) {
	q := NewQueue(1)
	id, _ := q.Submit(testEnv("a"))
	q.Approve(id, "reviewer", "ok")
	if _, err := q.Submit(testEnv("b")); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("unused approvals must not grow without bound: %v", err)
	}
}

func TestReadersNeverSeeAnItemChange(t *testing.T) {
	q := NewQueue(10)
	id, _ := q.Submit(testEnv("a"))
	seen := q.Pending()[0]
	q.Approve(id, "reviewer", "ok")
	if seen.Status != StatusPending || seen.Reviewer != "" {
		t.Fatalf("an item that was handed out changed: %+v", seen)
	}
}

func TestSubmittedActionIsACopy(t *testing.T) {
	q := NewQueue(10)
	env := testEnv("a")
	env.Parameters = map[string]any{"pr": 1}
	id, _ := q.Submit(env)
	env.Target, env.EvidenceHash, env.Parameters["pr"] = "swapped", "late", 2
	item, _ := q.Get(id)
	if item.Envelope.Target != "repo/main" || item.Envelope.EvidenceHash != "" || item.Envelope.Parameters["pr"] != 1 {
		t.Fatalf("the caller changed what reviewers see: %+v", item.Envelope)
	}
	if _, err := q.Approve(id, "reviewer", "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Consume(env); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("the approval covers an action that nobody reviewed: %v", err)
	}
}

// --- reviewer ---

func TestDecisionsNeedAnAuthorizedReviewer(t *testing.T) {
	q := NewQueue(10)
	id, _ := q.Submit(testEnv("a")) // tenant t1, agent-1
	for name, tc := range map[string]struct {
		caller authz.Caller
		want   error
	}{
		"anonymous":         {authz.Caller{}, ErrNoReviewer},
		"principal only":    {authz.Caller{Principal: "p"}, ErrNoReviewer},
		"no principal":      {authz.Caller{TenantID: "t1", Role: "admin"}, ErrNoReviewer},
		"other tenant":      {authz.Caller{TenantID: "t2", Principal: "p", Role: "admin"}, ErrNotFound},
		"the requester":     {authz.Caller{TenantID: "t1", Principal: "agent-1"}, ErrSelfApproval},
		"requester, global": {authz.Caller{TenantID: "t1", Principal: "agent-1", Global: true}, ErrSelfApproval},
	} {
		if _, err := q.ApproveAs(tc.caller, id, ""); !errors.Is(err, tc.want) {
			t.Errorf("%s: want %v, got %v", name, tc.want, err)
		}
	}
	if _, err := q.Approve(id, "", "ok"); !errors.Is(err, ErrNoReviewer) {
		t.Errorf("a decision without a name: %v", err)
	}
	wantStatus(t, q, id, StatusPending)
	if item, err := q.ApproveAs(authz.Caller{TenantID: "t1", Principal: "rita"}, id, "ok"); err != nil || item.Reviewer != "rita" {
		t.Errorf("got %+v, %v", item, err)
	}
}
