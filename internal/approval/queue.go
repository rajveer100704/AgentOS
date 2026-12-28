// Package approval holds actions that wait for a human decision.
//
// An approval goes through these states. Every transition happens under the queue's
// lock, and no lock is held while an action is carried out.
//
//	pending ──► approved ──► reserved ──► consumed       the action was carried out
//	   │           │  ▲          │
//	   │           │  └──────────┤                       released: it certainly was not sent
//	   │           │             └──► indeterminate      it was sent, but the outcome is unknown
//	   ├──► denied └──► expired
//	   └──► expired
//
// consumed, indeterminate, denied and expired are final. An indeterminate approval
// is spent: the action may have happened, so running it again needs a new decision.
//
// At most one approval per action (by fingerprint) is live, that is pending,
// approved or reserved, at any time.
package approval

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"sync"
	"time"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// Notifier receives approval lifecycle events.
type Notifier interface {
	NotifyReview(item *ApprovalItem) error
	NotifyApproved(item *ApprovalItem) error
	NotifyDenied(item *ApprovalItem) error
}

const (
	StatusPending       = "pending"
	StatusApproved      = "approved"
	StatusReserved      = "reserved"
	StatusConsumed      = "consumed"
	StatusIndeterminate = "indeterminate"
	StatusDenied        = "denied"
	StatusExpired       = "expired"
)

const (
	maxHistory = 1000
	// reservationLease bounds how long an action may be in flight. It only matters if
	// the holder of a reservation vanished without finishing it.
	reservationLease = 5 * time.Minute
)

var (
	// ErrQueueFull means the request was NOT recorded, so no approval is pending.
	ErrQueueFull = errors.New("approval queue is full")
	// ErrNotApproved means no unused, unexpired approval matches the exact action.
	ErrNotApproved = errors.New("no matching approval for this exact action")
	// ErrSelfApproval means the reviewer is the actor who asked for the action.
	ErrSelfApproval = errors.New("an actor cannot approve its own action")
	// ErrDuplicate means an approval with this ID exists, or this exact action already
	// has a live one. The existing approval is unchanged. See DuplicateError.
	ErrDuplicate = errors.New("approval already exists")
	// ErrInFlight means the same action is being carried out under an approval now.
	ErrInFlight = errors.New("this exact action is already being carried out")
	// ErrNoReviewer means the decision cannot be attributed to a principal.
	ErrNoReviewer = errors.New("a decision needs a reviewer with an authenticated principal")
	// ErrNotFound is also returned for an approval the caller may not see.
	ErrNotFound = errors.New("approval item not found")
)

// DuplicateError is an ErrDuplicate that names the approval that is in the way.
type DuplicateError struct{ ExistingID string }

func (e *DuplicateError) Error() string { return ErrDuplicate.Error() + ": " + e.ExistingID }
func (e *DuplicateError) Unwrap() error { return ErrDuplicate }

// ApprovalItem wraps an ActionEnvelope with review metadata. The queue never changes
// an item that it has handed out; a transition replaces it with a new one.
type ApprovalItem struct {
	ID            string                   `json:"id"`
	Envelope      *envelope.ActionEnvelope `json:"envelope"`
	Status        string                   `json:"status"`
	SubmittedAt   time.Time                `json:"submitted_at"`
	ExpireAt      time.Time                `json:"expire_at"`
	ReviewedAt    *time.Time               `json:"reviewed_at,omitempty"`
	Reviewer      string                   `json:"reviewer,omitempty"`
	ReviewComment string                   `json:"review_comment,omitempty"`
	// Fingerprint identifies the exact action under review. See ActionEnvelope.Fingerprint.
	Fingerprint string     `json:"fingerprint"`
	ReservedAt  *time.Time `json:"reserved_at,omitempty"`
	ConsumedAt  *time.Time `json:"consumed_at,omitempty"`
}

func (i *ApprovalItem) final() bool {
	switch i.Status {
	case StatusPending, StatusApproved, StatusReserved:
		return false
	default:
		return true
	}
}

// Queue manages approval items.
type Queue struct {
	mu        sync.RWMutex
	live      map[string]*ApprovalItem // pending, approved and reserved items by ID
	byAction  map[string]string        // fingerprint -> ID of the live item for that action
	history   []*ApprovalItem          // reviewed and expired items, oldest first
	maxSize   int                      // bounds live items
	Timeout   time.Duration
	notifiers []Notifier
}

func NewQueue(maxSize int) *Queue {
	return &Queue{
		live:     make(map[string]*ApprovalItem),
		byAction: make(map[string]string),
		history:  make([]*ApprovalItem, 0),
		maxSize:  maxSize,
		Timeout:  30 * time.Minute, // default timeout
	}
}

// AddNotifier registers a notifier to receive approval lifecycle events.
func (q *Queue) AddNotifier(n Notifier) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.notifiers = append(q.notifiers, n)
}

// notify must be called without the lock, because notifiers use the network.
func (q *Queue) notify(item *ApprovalItem, fn func(Notifier, *ApprovalItem) error) {
	q.mu.RLock()
	notifiers := q.notifiers
	q.mu.RUnlock()
	for _, n := range notifiers {
		if err := fn(n, item); err != nil {
			log.Printf("[approval] notifier error: %v", err)
		}
	}
}

// put stores the next version of an item. It keeps live, byAction and history
// consistent; nothing else may change them. The lock must be held.
func (q *Queue) put(item *ApprovalItem) {
	if item.final() {
		delete(q.live, item.ID)
		if q.byAction[item.Fingerprint] == item.ID {
			delete(q.byAction, item.Fingerprint)
		}
	} else {
		q.live[item.ID] = item
		q.byAction[item.Fingerprint] = item.ID
	}
	if item.Status == StatusPending {
		return
	}
	for i := len(q.history) - 1; i >= 0; i-- {
		if q.history[i].ID == item.ID {
			q.history[i] = item
			return
		}
	}
	q.history = append(q.history, item)
	if len(q.history) > maxHistory {
		q.history = q.history[len(q.history)-maxHistory:]
	}
}

// expire ends an item whose time is up. The lock must be held.
func (q *Queue) expire(item *ApprovalItem, now time.Time) {
	next := *item
	switch item.Status {
	case StatusPending:
		next.Status = StatusExpired
		next.ReviewedAt = &now
		next.Reviewer = "system"
		next.ReviewComment = "auto-denied: approval timeout exceeded"
	case StatusApproved:
		next.Status = StatusExpired // keeps the reviewer who approved it
	case StatusReserved:
		// Nobody reported how it went, so it may have happened.
		next.Status = StatusIndeterminate
	}
	q.put(&next)
}

func overdue(item *ApprovalItem, now time.Time) bool {
	if item.Status == StatusReserved {
		return now.Sub(*item.ReservedAt) >= reservationLease
	}
	return !now.Before(item.ExpireAt)
}

// current returns the live item for an action, after expiring an overdue one. The
// lock must be held.
func (q *Queue) current(fingerprint string, now time.Time) *ApprovalItem {
	item := q.live[q.byAction[fingerprint]]
	if item != nil && overdue(item, now) {
		q.expire(item, now)
		return nil
	}
	return item
}

// create adds a pending item for an action that has no live one. The lock must be held.
func (q *Queue) create(env *envelope.ActionEnvelope, fingerprint string, now time.Time) (*ApprovalItem, error) {
	if _, err := q.get(env.ID); err == nil {
		return nil, &DuplicateError{ExistingID: env.ID}
	}
	if len(q.live) >= q.maxSize {
		return nil, ErrQueueFull
	}
	// Readers get this envelope without a lock, so it must not be the caller's.
	copied := *env
	copied.Parameters = maps.Clone(env.Parameters)
	item := &ApprovalItem{
		ID:          env.ID,
		Envelope:    &copied,
		Status:      StatusPending,
		SubmittedAt: now,
		ExpireAt:    now.Add(q.Timeout),
		Fingerprint: fingerprint,
	}
	q.put(item)
	return item, nil
}

// Submit adds an ActionEnvelope to the approval queue. Returns the approval ID, which
// is the envelope's ID. It fails with a DuplicateError, and changes nothing, if that
// ID is taken or the same action already has a live approval.
func (q *Queue) Submit(env *envelope.ActionEnvelope) (string, error) {
	return q.submit(env, false)
}

// SubmitOnce is Submit, except that the live approval for the same action is
// returned if there is one. A client that polls does not fill the queue or flood the
// reviewers with copies.
func (q *Queue) SubmitOnce(env *envelope.ActionEnvelope) (string, error) {
	return q.submit(env, true)
}

func (q *Queue) submit(env *envelope.ActionEnvelope, reuse bool) (string, error) {
	fingerprint, err := env.Fingerprint()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()

	q.mu.Lock()
	if existing := q.current(fingerprint, now); existing != nil {
		q.mu.Unlock()
		if reuse {
			return existing.ID, nil
		}
		return "", &DuplicateError{ExistingID: existing.ID}
	}
	item, err := q.create(env, fingerprint, now)
	q.mu.Unlock()
	if err != nil {
		return "", err
	}

	q.notify(item, Notifier.NotifyReview)
	return item.ID, nil
}

// Reserve is what a gateway calls before it carries out an action that needs review. It
//   - reserves the approval for exactly this action, and returns the reservation; or
//   - returns the ID of the request that is still pending; or
//   - fails with ErrInFlight if a concurrent attempt holds the approval; or
//   - returns nothing if the action has no live approval. SubmitOnce then requests one.
//
// The decision may be made between Reserve and SubmitOnce. That is safe: SubmitOnce
// returns any live approval, so it never opens a second request, and the next attempt
// uses the decision.
func (q *Queue) Reserve(env *envelope.ActionEnvelope) (*Reservation, string, error) {
	fingerprint, err := identify(env)
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC()

	q.mu.Lock()
	defer q.mu.Unlock()
	item := q.current(fingerprint, now)
	switch {
	case item == nil:
		return nil, "", nil
	case item.Status == StatusApproved:
		return q.reserve(item, now), item.ID, nil
	case item.Status == StatusReserved:
		return nil, item.ID, ErrInFlight
	default:
		return nil, item.ID, nil
	}
}

func identify(env *envelope.ActionEnvelope) (string, error) {
	if !env.HasIdentity() {
		return "", envelope.ErrNoIdentity
	}
	return env.Fingerprint()
}

// reserve takes an approved item. The lock must be held.
func (q *Queue) reserve(item *ApprovalItem, now time.Time) *Reservation {
	next := *item
	next.Status = StatusReserved
	next.ReservedAt = &now
	q.put(&next)
	return &Reservation{queue: q, item: &next}
}

// Reservation is the exclusive right to carry out one approved action once. The
// holder must finish it with Commit, Release or Abandon. Only the first of these has
// an effect, so `defer r.Abandon()` is a safe default for every path that forgets.
type Reservation struct {
	queue *Queue
	item  *ApprovalItem
}

// Item returns the approval as it was reserved.
func (r *Reservation) Item() *ApprovalItem { return r.item }

// Commit reports that the action was carried out.
func (r *Reservation) Commit() { r.finish(StatusConsumed) }

// Release reports that the action was certainly not sent. The approval can be used
// again until it expires.
func (r *Reservation) Release() { r.finish(StatusApproved) }

// Abandon reports that the action may or may not have been carried out. The approval
// is spent.
func (r *Reservation) Abandon() { r.finish(StatusIndeterminate) }

func (r *Reservation) finish(status string) {
	q := r.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	// The pointer comparison makes a second call, and a call after the lease ran out,
	// do nothing: by then the item was replaced.
	if q.live[r.item.ID] != r.item {
		return
	}
	now := time.Now().UTC()
	next := *r.item
	next.Status = status
	if status == StatusApproved {
		next.ReservedAt = nil
	} else {
		next.ConsumedAt = &now
	}
	q.put(&next)
}

// Consume atomically uses up the approval for exactly this action, for callers that
// need no reservation. It succeeds at most once per approval, only before the
// approval's expiry, and only if the tenant, principal, session, task, protocol, tool,
// target, capability, resource and parameters all equal those that were reviewed.
// Otherwise it returns ErrNotApproved (or ErrNoIdentity) and changes nothing.
func (q *Queue) Consume(env *envelope.ActionEnvelope) (*ApprovalItem, error) {
	fingerprint, err := identify(env)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()

	q.mu.Lock()
	defer q.mu.Unlock()
	item := q.current(fingerprint, now)
	if item == nil || item.Status != StatusApproved {
		return nil, ErrNotApproved
	}
	used := *item
	used.Status = StatusConsumed
	used.ConsumedAt = &now
	q.put(&used)
	return &used, nil
}

// Pending returns all pending items.
func (q *Queue) Pending() []*ApprovalItem {
	q.mu.RLock()
	defer q.mu.RUnlock()

	items := make([]*ApprovalItem, 0, len(q.live))
	for _, item := range q.live {
		if item.Status == StatusPending {
			items = append(items, item)
		}
	}
	return items
}

// Get returns an item by ID (live or history).
func (q *Queue) Get(id string) (*ApprovalItem, error) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.get(id)
}

func (q *Queue) get(id string) (*ApprovalItem, error) {
	if item, ok := q.live[id]; ok {
		return item, nil
	}
	for _, item := range q.history {
		if item.ID == id {
			return item, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// Approve marks an item as approved. The caller vouches for the reviewer's name and
// authority; for a remote caller use ApproveAs.
func (q *Queue) Approve(id, reviewer, comment string) (*ApprovalItem, error) {
	return q.resolve(id, StatusApproved, reviewer, comment)
}

// Deny marks an item as denied. The same caution as for Approve applies.
func (q *Queue) Deny(id, reviewer, comment string) (*ApprovalItem, error) {
	return q.resolve(id, StatusDenied, reviewer, comment)
}

// ApproveAs approves an item on behalf of an authenticated caller. The caller must be
// bound to a principal and have access to the tenant that asked for the action.
func (q *Queue) ApproveAs(caller authz.Caller, id, comment string) (*ApprovalItem, error) {
	return q.resolveAs(caller, id, StatusApproved, comment)
}

// DenyAs is the counterpart of ApproveAs.
func (q *Queue) DenyAs(caller authz.Caller, id, comment string) (*ApprovalItem, error) {
	return q.resolveAs(caller, id, StatusDenied, comment)
}

func (q *Queue) resolveAs(caller authz.Caller, id, status, comment string) (*ApprovalItem, error) {
	if !caller.Authenticated() || caller.Principal == "" {
		return nil, ErrNoReviewer
	}
	if _, err := q.GetAs(caller, id); err != nil {
		return nil, err
	}
	// An item's tenant never changes, so the check above still holds here.
	return q.resolve(id, status, caller.Principal, comment)
}

// GetAs returns an item the caller may see. Any other item looks nonexistent.
func (q *Queue) GetAs(caller authz.Caller, id string) (*ApprovalItem, error) {
	item, err := q.Get(id)
	if err != nil {
		return nil, err
	}
	if !caller.CanAccess(item.Envelope.Actor.TenantID) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return item, nil
}

func (q *Queue) resolve(id, status, reviewer, comment string) (*ApprovalItem, error) {
	if reviewer == "" {
		return nil, ErrNoReviewer
	}
	now := time.Now().UTC()

	q.mu.Lock()
	item, ok := q.live[id]
	if !ok || item.Status != StatusPending {
		q.mu.Unlock()
		return nil, errors.New("approval item not found or already reviewed: " + id)
	}
	if status == StatusApproved {
		if reviewer == item.Envelope.Actor.ID {
			q.mu.Unlock()
			return nil, ErrSelfApproval
		}
		if overdue(item, now) {
			q.mu.Unlock()
			return nil, errors.New("approval item has expired: " + id)
		}
		// What the reviewer saw must still be what was submitted.
		if current, err := item.Envelope.Fingerprint(); err != nil || current != item.Fingerprint {
			q.mu.Unlock()
			return nil, errors.New("action changed after it was submitted: " + id)
		}
	}
	next := *item
	next.Status = status
	next.ReviewedAt = &now
	next.Reviewer = reviewer
	next.ReviewComment = comment
	q.put(&next)
	q.mu.Unlock()

	if status == StatusApproved {
		q.notify(&next, Notifier.NotifyApproved)
	} else {
		q.notify(&next, Notifier.NotifyDenied)
	}
	return &next, nil
}

// CleanupExpired ends items that ran out of time. Returns how many pending requests
// expired without a decision.
func (q *Queue) CleanupExpired() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	now := time.Now().UTC()
	expired := 0
	for _, item := range q.live {
		if overdue(item, now) {
			if item.Status == StatusPending {
				expired++
			}
			q.expire(item, now)
		}
	}
	return expired
}

// History returns the most recent N reviewed or expired items.
func (q *Queue) History(limit int) []*ApprovalItem {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return last(q.history, limit)
}

func last(items []*ApprovalItem, limit int) []*ApprovalItem {
	if limit <= 0 || limit > len(items) {
		limit = len(items)
	}
	result := make([]*ApprovalItem, limit)
	copy(result, items[len(items)-limit:])
	return result
}
