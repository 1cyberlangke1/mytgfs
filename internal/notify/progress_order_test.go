package notify

import (
	"sync"
	"testing"
	"time"
)

type orderingSender struct {
	mu              sync.Mutex
	inUpdate        bool
	overlapDetected bool
	startedUpdate   chan struct{}
	releaseUpdate   chan struct{}
	ops             []string
	once            sync.Once
}

func (s *orderingSender) Send(string, string) error { return nil }

func (s *orderingSender) UpdateProgress(string, string, int) error {
	s.mu.Lock()
	s.inUpdate = true
	s.mu.Unlock()
	s.once.Do(func() { close(s.startedUpdate) })
	<-s.releaseUpdate
	s.mu.Lock()
	s.inUpdate = false
	s.ops = append(s.ops, "update")
	s.mu.Unlock()
	return nil
}

func (s *orderingSender) ClearProgress() error {
	s.mu.Lock()
	if s.inUpdate {
		s.overlapDetected = true
	}
	s.ops = append(s.ops, "clear")
	s.mu.Unlock()
	return nil
}

// TestUpdateAndClearProgressAreSerialized verifies ClearProgress cannot overtake an in-flight UpdateProgress.
func TestUpdateAndClearProgressAreSerialized(t *testing.T) {
	sender := &orderingSender{
		startedUpdate: make(chan struct{}),
		releaseUpdate: make(chan struct{}),
	}
	h := NewHub(Options{
		Sender:          sender,
		ProgressEnabled: func() bool { return true },
	})
	t.Cleanup(h.Close)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		h.UpdateProgress(1, "title", "50%", 50)
	}()

	select {
	case <-sender.startedUpdate:
	case <-time.After(2 * time.Second):
		t.Fatal("UpdateProgress did not start")
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		h.UpdateProgress(0, "", "", 0)
	}()

	time.Sleep(30 * time.Millisecond)
	close(sender.releaseUpdate)
	wg.Wait()

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if sender.overlapDetected {
		t.Fatal("ClearProgress ran concurrently with UpdateProgress")
	}
	if len(sender.ops) != 2 || sender.ops[0] != "update" || sender.ops[1] != "clear" {
		t.Fatalf("ops = %v, want [update clear]", sender.ops)
	}
}
