package approval

import (
	"errors"
	"log"
	"sync"
	"time"

	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// Notifier receives approval lifecycle events.
type Notifier interface {
	NotifyReview(item *ApprovalItem) error
	NotifyApproved(item *ApprovalItem) error
	NotifyDenied(item *ApprovalItem) error
}

const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
	StatusConsumed = "consumed"
)

var (
	// ErrQueueFull means the request was NOT recorded, so no approval is pending.
	ErrQueueFull = errors.New("approval queue is full")
	// ErrNotApproved means no unused, unexpired approval matches the exact action.
	ErrNotApproved = errors.New("no matching approval for this exact action")
	// ErrSelfApproval means the reviewer is the actor who asked for the action.
	ErrSelfApproval = errors.New("an actor cannot approve its own action")
)

// ApprovalItem wraps an ActionEnvelope with review metadata.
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
	ConsumedAt  *time.Time `json:"consumed_at,omitempty"`
}

// Queue manages pending approval items.
type Queue struct {
	mu        sync.RWMutex
	pending   map[string]*ApprovalItem
	history   []*ApprovalItem
	grants    map[string]*ApprovalItem // unused approvals by action fingerprint
	maxSize   int
	Timeout   time.Duration
	notifiers []Notifier
}

func NewQueue(maxSize int) *Queue {
	return &Queue{
		pending: make(map[string]*ApprovalItem),
		history: make([]*ApprovalItem, 0),
		grants:  make(map[string]*ApprovalItem),
		maxSize: maxSize,
		Timeout: 30 * time.Minute, // default timeout
	}
}

// AddNotifier registers a notifier to receive approval lifecycle events.
func (q *Queue) AddNotifier(n Notifier) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.notifiers = append(q.notifiers, n)
}

func (q *Queue) notify(item *ApprovalItem, fn func(Notifier, *ApprovalItem) error) {
	for _, n := range q.notifiers {
		if err := fn(n, item); err != nil {
			log.Printf("[approval] notifier error: %v", err)
		}
	}
}

// Submit adds an ActionEnvelope to the approval queue. Returns the approval ID.
func (q *Queue) Submit(env *envelope.ActionEnvelope) (string, error) {
	return q.submit(env, false)
}

// SubmitOnce is Submit, except that an unexpired pending request for the same
// action is reused. A client that polls does not fill the queue or flood the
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

	if reuse {
		for id, item := range q.pending {
			if item.Fingerprint == fingerprint && now.Before(item.ExpireAt) {
				q.mu.Unlock()
				return id, nil
			}
		}
	}

	if len(q.pending) >= q.maxSize {
		q.mu.Unlock()
		return "", ErrQueueFull
	}

	item := &ApprovalItem{
		ID:          env.ID,
		Envelope:    env,
		Status:      StatusPending,
		SubmittedAt: now,
		ExpireAt:    now.Add(q.Timeout),
		Fingerprint: fingerprint,
	}
	q.pending[item.ID] = item
	q.mu.Unlock()

	q.notify(item, Notifier.NotifyReview)
	return item.ID, nil
}

// Pending returns all pending items.
func (q *Queue) Pending() []*ApprovalItem {
	q.mu.RLock()
	defer q.mu.RUnlock()

	items := make([]*ApprovalItem, 0, len(q.pending))
	for _, item := range q.pending {
		items = append(items, item)
	}
	return items
}

// Get returns an item by ID (pending or history).
func (q *Queue) Get(id string) (*ApprovalItem, error) {
	q.mu.RLock()
	defer q.mu.RUnlock()

	if item, ok := q.pending[id]; ok {
		return item, nil
	}
	for _, item := range q.history {
		if item.ID == id {
			return item, nil
		}
	}
	return nil, errors.New("approval item not found: " + id)
}

// Approve marks an item as approved.
func (q *Queue) Approve(id, reviewer, comment string) (*ApprovalItem, error) {
	return q.resolve(id, StatusApproved, reviewer, comment)
}

// Deny marks an item as denied.
func (q *Queue) Deny(id, reviewer, comment string) (*ApprovalItem, error) {
	return q.resolve(id, StatusDenied, reviewer, comment)
}

func (q *Queue) resolve(id, status, reviewer, comment string) (*ApprovalItem, error) {
	q.mu.Lock()

	item, ok := q.pending[id]
	if !ok {
		q.mu.Unlock()
		return nil, errors.New("approval item not found or already reviewed: " + id)
	}

	now := time.Now().UTC()
	if status == StatusApproved {
		if reviewer == item.Envelope.Actor.ID {
			q.mu.Unlock()
			return nil, ErrSelfApproval
		}
		if !now.Before(item.ExpireAt) {
			q.mu.Unlock()
			return nil, errors.New("approval item has expired: " + id)
		}
		// What the reviewer saw must still be what was submitted.
		if current, err := item.Envelope.Fingerprint(); err != nil || current != item.Fingerprint {
			q.mu.Unlock()
			return nil, errors.New("action changed after it was submitted: " + id)
		}
		q.grants[item.Fingerprint] = item
	}
	item.Status = status
	item.ReviewedAt = &now
	item.Reviewer = reviewer
	item.ReviewComment = comment

	delete(q.pending, id)
	q.history = append(q.history, item)

	// Cap history at 1000
	if len(q.history) > 1000 {
		q.history = q.history[len(q.history)-1000:]
	}

	q.mu.Unlock()

	if status == StatusApproved {
		q.notify(item, Notifier.NotifyApproved)
	} else if status == StatusDenied {
		q.notify(item, Notifier.NotifyDenied)
	}

	return item, nil
}

// Consume atomically uses up the approval for exactly this action. It succeeds at
// most once per approval, only before the approval's expiry, and only if the
// tenant, principal, session, task, protocol, tool, target, capability, resource
// and parameters all equal those that were reviewed. Otherwise it returns
// ErrNotApproved (or ErrNoIdentity) and changes nothing.
func (q *Queue) Consume(env *envelope.ActionEnvelope) (*ApprovalItem, error) {
	if !env.HasIdentity() {
		return nil, envelope.ErrNoIdentity
	}
	fingerprint, err := env.Fingerprint()
	if err != nil {
		return nil, err
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	granted, ok := q.grants[fingerprint]
	if !ok {
		return nil, ErrNotApproved
	}
	delete(q.grants, fingerprint)
	now := time.Now().UTC()
	if !now.Before(granted.ExpireAt) {
		return nil, ErrNotApproved
	}
	// Replace the history entry instead of editing it: readers may hold the old pointer.
	used := *granted
	used.Status = StatusConsumed
	used.ConsumedAt = &now
	for i, item := range q.history {
		if item == granted {
			q.history[i] = &used
			break
		}
	}
	return &used, nil
}

// CleanupExpired auto-denies items that have exceeded their expiration time.
// Returns the number of items expired.
func (q *Queue) CleanupExpired() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	now := time.Now().UTC()
	expired := 0
	for id, item := range q.pending {
		if now.After(item.ExpireAt) {
			item.Status = StatusExpired
			item.ReviewedAt = &now
			item.Reviewer = "system"
			item.ReviewComment = "auto-denied: approval timeout exceeded"
			delete(q.pending, id)
			q.history = append(q.history, item)
			expired++
		}
	}

	for fingerprint, item := range q.grants {
		if !now.Before(item.ExpireAt) {
			delete(q.grants, fingerprint)
		}
	}

	// Cap history at 1000
	if len(q.history) > 1000 {
		q.history = q.history[len(q.history)-1000:]
	}

	return expired
}

// History returns the most recent N resolved items.
func (q *Queue) History(limit int) []*ApprovalItem {
	q.mu.RLock()
	defer q.mu.RUnlock()

	if limit <= 0 || limit > len(q.history) {
		limit = len(q.history)
	}
	start := len(q.history) - limit
	result := make([]*ApprovalItem, limit)
	copy(result, q.history[start:])
	return result
}
