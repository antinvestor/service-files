package handler

import (
	"sync"
	"time"
)

// livenessProbeThrottle bounds destination probing to one attempt per link
// per window. The gate lives on the request path; stale entries are dropped
// lazily when the map grows, with no background timer.
const livenessProbeThrottle = 15 * time.Minute

const livenessGateCap = 10000

type linkProbeState struct {
	mu        sync.Mutex
	lastProbe time.Time
}

type livenessGate struct {
	mu     sync.Mutex
	states map[string]*linkProbeState
}

func newLivenessGate() *livenessGate {
	return &livenessGate{states: make(map[string]*linkProbeState)}
}

// allow reports whether this click should enqueue a probe. A refused call
// leaves the previous attempt's timestamp in place.
func (g *livenessGate) allow(linkID string) bool {
	g.evict()

	g.mu.Lock()
	state, ok := g.states[linkID]
	if !ok {
		state = &linkProbeState{}
		g.states[linkID] = state
	}
	g.mu.Unlock()

	state.mu.Lock()
	defer state.mu.Unlock()
	if time.Since(state.lastProbe) < livenessProbeThrottle {
		return false
	}
	state.lastProbe = time.Now()
	return true
}

// cancel undoes allow when the click could not be published, so the next
// request can try the probe again.
func (g *livenessGate) cancel(linkID string) {
	g.mu.Lock()
	state, ok := g.states[linkID]
	g.mu.Unlock()
	if !ok {
		return
	}
	state.mu.Lock()
	state.lastProbe = time.Time{}
	state.mu.Unlock()
}

func (g *livenessGate) evict() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.states) < livenessGateCap {
		return
	}
	cutoff := time.Now().Add(-livenessProbeThrottle)
	for id, state := range g.states {
		state.mu.Lock()
		stale := state.lastProbe.Before(cutoff)
		state.mu.Unlock()
		if stale {
			delete(g.states, id)
		}
	}
}
