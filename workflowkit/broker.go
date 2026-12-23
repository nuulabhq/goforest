package workflowkit

import "sync"

// Update is a live change pushed to subscribers (the SSE stream).
type Update struct {
	Type       string      `json:"type"` // run.updated, node.updated, workflow.updated, workflow.deleted, event.received
	TenantID   string      `json:"tenant_id"`
	WorkflowID string      `json:"workflow_id,omitempty"`
	RunID      string      `json:"run_id,omitempty"`
	Run        *RunSummary `json:"run,omitempty"`
	Node       *NodeRun    `json:"node,omitempty"`
	Event      *Event      `json:"event,omitempty"`
}

// SubscribeFilter selects updates. Empty fields match everything.
type SubscribeFilter struct {
	TenantID   string
	WorkflowID string
	RunID      string
}

func (f SubscribeFilter) match(u Update) bool {
	if f.TenantID != "" && u.TenantID != f.TenantID {
		return false
	}
	if f.WorkflowID != "" && u.WorkflowID != f.WorkflowID {
		return false
	}
	if f.RunID != "" && u.RunID != f.RunID {
		return false
	}
	return true
}

type subscriber struct {
	f  SubscribeFilter
	ch chan Update
}

type broker struct {
	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	closed bool
}

func newBroker() *broker { return &broker{subs: map[*subscriber]struct{}{}} }

// publish delivers u to matching subscribers, dropping it for subscribers
// whose buffer is full (they resync by refetching).
func (b *broker) publish(u Update) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		if s.f.match(u) {
			select {
			case s.ch <- u:
			default:
			}
		}
	}
}

func (b *broker) subscribe(f SubscribeFilter) (<-chan Update, func()) {
	s := &subscriber{f: f, ch: make(chan Update, 256)}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(s.ch)
		return s.ch, func() {}
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return s.ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if _, ok := b.subs[s]; ok {
				delete(b.subs, s)
				close(s.ch)
			}
			b.mu.Unlock()
		})
	}
}

func (b *broker) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for s := range b.subs {
		close(s.ch)
		delete(b.subs, s)
	}
}

// Subscribe streams live updates matching f until cancel is called or the
// kit closes (the channel is then closed).
func (k *Kit) Subscribe(f SubscribeFilter) (<-chan Update, func()) {
	return k.broker.subscribe(f)
}
