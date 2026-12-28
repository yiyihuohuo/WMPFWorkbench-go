package source

import "testing"

// The desktop and CLI must share each compiled program, even if their first
// requests overlap. Run this test alone under -race to exercise cold access.
func TestSharedPatternsConcurrent(t *testing.T) {
	type result struct {
		api  APIPatterns
		page PagePatterns
	}
	const workers = 16
	start := make(chan struct{})
	results := make(chan result, workers)
	for range workers {
		go func() {
			<-start
			results <- result{SharedAPIPatterns(), SharedPagePatterns()}
		}()
	}
	close(start)
	first := <-results
	if first.api.URLs == nil || first.page.JSURLPath == nil {
		t.Fatal("uninitialized expressions")
	}
	for range workers - 1 {
		if got := <-results; got != first {
			t.Error("different compiled patterns returned")
		}
	}
}
