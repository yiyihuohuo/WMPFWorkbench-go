package macpreview

import (
	"errors"
	"slices"
	"time"
)

const maxTraceEntries = 200

// TraceEntry records one bounded user/agent action inside the current preview
// session. It never stores host paths, source code or arbitrary page text.
type TraceEntry struct {
	Seq         int    `json:"seq"`
	Timestamp   string `json:"timestamp"`
	Action      string `json:"action"`
	Method      string `json:"method,omitempty"`
	Target      string `json:"target,omitempty"`
	RouteBefore string `json:"route_before,omitempty"`
	RouteAfter  string `json:"route_after,omitempty"`
	DepthAfter  int    `json:"depth_after,omitempty"`
	OK          bool   `json:"ok"`
	Detail      string `json:"detail,omitempty"`
}

// recordTrace appends an action entry under m.mu.
func (m *Manager) recordTrace(entry TraceEntry) {
	m.traceSeq++
	entry.Seq = m.traceSeq
	entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	if len(m.trace) >= maxTraceEntries {
		copy(m.trace, m.trace[1:])
		m.trace[len(m.trace)-1] = entry
		return
	}
	m.trace = append(m.trace, entry)
}

func (m *Manager) Trace(session string, limit int) ([]TraceEntry, Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session != "" && session != m.state.SessionID {
		return nil, Status{}, errors.New("指定的会话已结束")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > maxTraceEntries {
		limit = maxTraceEntries
	}
	entries := m.trace
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return slices.Clone(entries), m.state, nil
}

func (m *Manager) ClearTrace(session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session != "" && session != m.state.SessionID {
		return errors.New("指定的会话已结束")
	}
	m.trace = nil
	return nil
}
