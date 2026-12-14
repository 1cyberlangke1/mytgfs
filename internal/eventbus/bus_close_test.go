package eventbus

import (
	"testing"
	"time"
)

// TestPublishEveryAfterCloseDoesNotScheduleTimer verifies PublishEvery checks b.closed before time.AfterFunc.
func TestPublishEveryAfterCloseDoesNotScheduleTimer(t *testing.T) {
	b := New()
	b.PublishEvery("progress", 5*time.Second)
	b.Close()

	b.PublishEvery("progress", 5*time.Second)
	b.mu.Lock()
	n := len(b.later)
	for topic, timer := range b.later {
		timer.Stop()
		delete(b.later, topic)
	}
	b.mu.Unlock()
	if n != 0 {
		t.Fatalf("PublishEvery after Close scheduled %d timer(s), want 0", n)
	}
}
