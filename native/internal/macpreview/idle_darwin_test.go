package macpreview

import (
	"testing"
	"time"
)

func TestCompileCacheIdleRelease(t *testing.T) {
	c := compilerCache{entries: make([]compilerResult, 2), idleFor: time.Hour}
	c.store(compilerResult{key: "page", html: []byte("html")})
	c.mu.Lock()
	timer := c.expiry.timer
	c.expiry.deadline = time.Now().Add(-time.Second)
	c.mu.Unlock()
	held, ok := c.lookup("page")
	if !ok || timer == nil {
		t.Fatal("missing entry or expiry timer")
	}
	c.mu.Lock()
	if c.expiry.timer != timer || time.Until(c.expiry.deadline) < time.Minute {
		c.mu.Unlock()
		t.Fatal("hit did not renew the existing idle timer")
	}
	// Simulate the original timer firing just before the renewed deadline.
	// It must re-arm using the new deadline rather than immediately evict.
	c.expiry.deadline = time.Now().Add(30 * time.Millisecond)
	timer.Reset(0)
	c.mu.Unlock()
	timeout := time.After(3 * time.Second)
	for {
		c.mu.Lock()
		done := c.expiry.timer == nil
		released := len(c.entries) == 2 && c.entries[0].key == "" && c.entries[0].html == nil
		early := time.Now().Before(c.expiry.deadline)
		c.mu.Unlock()
		if done {
			if !released || early || string(held.html) != "html" {
				t.Fatal("early eviction, retained cache, or modified reader")
			}
			break
		}
		select {
		case <-timeout:
			t.Fatal("idle cache never released")
		case <-time.After(time.Millisecond):
		}
	}
	c.store(compilerResult{key: "next", html: []byte("new")})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.expiry.timer == nil || c.entries[0].key != "next" {
		t.Fatal("cache could not be reused after idle")
	}
	c.expiry.timer.Stop()
}
