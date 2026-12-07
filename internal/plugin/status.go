package plugin

import (
	"sync"
	"time"
)

const heartbeatOnlineWindow = 45 * time.Second

type statusEntry struct {
	lastSeen time.Time
	lastSend time.Time
}

type StatusRegistry struct {
	mu      sync.RWMutex
	entries map[string]statusEntry
}

func NewStatusRegistry() *StatusRegistry {
	return &StatusRegistry{entries: map[string]statusEntry{}}
}

func (r *StatusRegistry) Heartbeat(pluginID string, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[pluginID]
	entry.lastSeen = at.UTC()
	r.entries[pluginID] = entry
}

func (r *StatusRegistry) Sent(pluginID string, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.entries[pluginID]
	entry.lastSend = at.UTC()
	r.entries[pluginID] = entry
}

func (r *StatusRegistry) Snapshot(pluginID string, now time.Time) RuntimeStatus {
	if r == nil {
		return RuntimeStatus{Status: StatusUnknown}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.entries[pluginID]
	if !ok || entry.lastSeen.IsZero() {
		return RuntimeStatus{Status: StatusUnknown}
	}
	seen := entry.lastSeen
	result := RuntimeStatus{Status: StatusOffline, LastSeenAt: &seen}
	if now.Sub(seen) <= heartbeatOnlineWindow {
		result.Status = StatusOnline
	}
	if !entry.lastSend.IsZero() {
		sent := entry.lastSend
		result.LastSendAt = &sent
	}
	return result
}
