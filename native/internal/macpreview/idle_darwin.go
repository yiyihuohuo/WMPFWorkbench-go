package macpreview

import (
	"sync"
	"time"
)

const previewIdleTTL = 3 * time.Minute

// idleExpiry is protected by the owning cache's mutex. Reuse one timer
// across hits; the callback rechecks the latest deadline under that mutex.
// release must only reference the cache, not a particular cached payload.
type idleExpiry struct {
	timer    *time.Timer
	deadline time.Time
}

func (e *idleExpiry) armLocked(mu sync.Locker, deadline time.Time, release func()) {
	e.deadline = deadline
	if e.timer != nil {
		return
	}
	e.timer = time.AfterFunc(time.Until(deadline), func() {
		mu.Lock()
		defer mu.Unlock()
		if remaining := time.Until(e.deadline); remaining > 0 {
			e.timer.Reset(remaining)
			return
		}
		e.timer = nil
		release()
	})
}
