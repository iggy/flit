package agent

import (
	"context"
	"sync"
	"time"

	flitv1 "github.com/iggy/flit/server/gen/flit/v1"
	"github.com/iggy/flit/server/internal/llm"
)

// Per-model concurrency (providers[].concurrency): every model call any
// session, subagent or background task makes goes through the Manager's
// llm.Limiter, which holds calls over the limit back until one ends.

// Limiter is the limiter every model call flit makes shares. Other
// packages making model calls (learning) use it too, and the config
// watcher calls its Changed.
func (m *Manager) Limiter() *llm.Limiter { return m.limiter }

// How long a learned llama.cpp slot count is trusted, and how long to wait
// before asking again after the server couldn't say (vars for tests).
var (
	slotCountTTL       = 10 * time.Minute
	slotCountRetry     = 30 * time.Second
	slotCountFetchWait = 5 * time.Second
)

// slotCounts caches llama.cpp models' slot counts.
type slotCounts struct {
	mu    sync.Mutex
	known map[slotKey]slotCount
	// fetch serializes asking the servers, so a burst of calls asks once.
	fetch sync.Mutex
}

type slotKey struct{ provider, model string }

type slotCount struct {
	n  int // 0: the server didn't say
	at time.Time
}

func (c *slotCounts) get(k slotKey) (slotCount, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sc, ok := c.known[k]
	return sc, ok
}

func (c *slotCounts) fresh(k slotKey) bool {
	sc, ok := c.get(k)
	if !ok {
		return false
	}
	ttl := slotCountTTL
	if sc.n == 0 {
		ttl = slotCountRetry
	}
	return time.Since(sc.at) < ttl
}

// modelLimit is the concurrency limit for model on provider: the config's
// (providers[].concurrency, per model), else for a llama.cpp server the
// model's slot count once learned, else none (0).
func (m *Manager) modelLimit(provider, model string) int {
	if n, set := m.cfg().Concurrency(provider, model); set {
		return n
	}
	if llama, _ := m.isLlamaCpp(provider); !llama {
		return 0
	}
	sc, _ := m.slots.get(slotKey{provider, model})
	return sc.n
}

// learnSlots asks a llama.cpp server how many slots model has, when its
// limit comes from that and the count isn't known or is stale (the
// Limiter's prepare hook). A server that can't say means no limit for now.
func (m *Manager) learnSlots(ctx context.Context, provider, model string) {
	if _, set := m.cfg().Concurrency(provider, model); set {
		return
	}
	llama, router := m.isLlamaCpp(provider)
	k := slotKey{provider, model}
	if !llama || m.slots.fresh(k) {
		return
	}
	m.slots.fetch.Lock()
	defer m.slots.fetch.Unlock()
	if m.slots.fresh(k) {
		return
	}
	p, ok := m.cfg().Provider(provider)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, slotCountFetchWait)
	defer cancel()
	slots, err := m.llamaClient(p, router).Slots(ctx, model)
	if err != nil && ctx.Err() != nil {
		// Cut short (the call was cancelled): don't remember a failure.
		return
	}
	n := len(slots)
	if err != nil {
		n = 0
		m.log.Debug("llama.cpp slot count unknown; no concurrency limit for now", "provider", provider, "model", model, "err", err)
	}
	m.slots.mu.Lock()
	if m.slots.known == nil {
		m.slots.known = map[slotKey]slotCount{}
	}
	old := m.slots.known[k]
	m.slots.known[k] = slotCount{n: n, at: time.Now()}
	m.slots.mu.Unlock()
	if old.n != n {
		if n > 0 {
			m.log.Info("llama.cpp model's concurrency limited to its slot count", "provider", provider, "model", model, "slots", n)
		}
		// A raised (or lifted) limit lets waiting calls in.
		m.limiter.Changed()
	}
}

// limitHandlers returns the llm.Handler Queued and Admitted funcs for a
// call: while it waits for a slot it is marked queued on call (so
// watchWait doesn't report llama.cpp's view of the wait over flit's own)
// and the wait is logged and recorded as ModelCallWaiting events through
// appendEv. call may be nil.
func (s *session) limitHandlers(msgID string, attempt int32, provider, model string, call *liveCall,
	appendEv func(*flitv1.Event) error, appendErr *error) (queued func(int), admitted func()) {
	waiting := func(reason flitv1.ModelWaitReason, limit int) {
		if err := appendEv(&flitv1.Event{Payload: &flitv1.Event_ModelCallWaiting{ModelCallWaiting: &flitv1.ModelCallWaiting{
			MessageId: msgID, Attempt: attempt, Reason: reason, TotalSlots: int32(limit),
		}}}); err != nil && *appendErr == nil {
			*appendErr = err
		}
	}
	queued = func(limit int) {
		s.setQueued(call, true)
		s.m.log.Info("model call waiting for its turn (concurrency limit)", "session", s.snapshot().ID, "message", msgID,
			"provider", provider, "model", model, "limit", limit)
		waiting(flitv1.ModelWaitReason_MODEL_WAIT_REASON_CONCURRENCY_LIMIT, limit)
	}
	admitted = func() {
		s.setQueued(call, false)
		s.m.log.Info("model call got its turn", "session", s.snapshot().ID, "message", msgID, "provider", provider, "model", model)
		waiting(flitv1.ModelWaitReason_MODEL_WAIT_REASON_UNSPECIFIED, 0)
	}
	return queued, admitted
}

func (s *session) setQueued(c *liveCall, queued bool) {
	if c == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c.queued = queued
}

// appendFunc adapts s.append for limitHandlers.
func (s *session) appendFunc(ev *flitv1.Event) error {
	_, err := s.append(ev)
	return err
}

func (s *session) callQueued(c *liveCall) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.queued
}
