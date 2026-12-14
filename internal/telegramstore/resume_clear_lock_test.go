package telegramstore

import (
	"sync"
	"testing"
	"time"
)

type overlapResumeStore struct {
	mu           sync.Mutex
	inClear      bool
	overlap      bool
	clearStarted chan struct{}
	clearRelease chan struct{}
	once         sync.Once
}

func (o *overlapResumeStore) Load(string) (*UploadResume, error) { return nil, nil }

func (o *overlapResumeStore) Save(string, *UploadResume) error {
	o.mu.Lock()
	if o.inClear {
		o.overlap = true
	}
	o.mu.Unlock()
	return nil
}

func (o *overlapResumeStore) Clear(string) error {
	o.mu.Lock()
	o.inClear = true
	o.mu.Unlock()
	o.once.Do(func() { close(o.clearStarted) })
	<-o.clearRelease
	o.mu.Lock()
	o.inClear = false
	o.mu.Unlock()
	return nil
}

// TestClearResumeHoldsSaveMuAcrossClear verifies saveResume cannot overlap with resumeStore.Clear.
func TestClearResumeHoldsSaveMuAcrossClear(t *testing.T) {
	rs := &overlapResumeStore{
		clearStarted: make(chan struct{}),
		clearRelease: make(chan struct{}),
	}
	st := New(nil, 1)
	st.SetResumeStore(rs)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		st.clearResume("k1")
	}()

	select {
	case <-rs.clearStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Clear did not start")
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		st.saveResume("k1", &UploadResume{FileID: 7, PartSize: 512, TotalParts: 2}, map[int]bool{0: true})
	}()

	time.Sleep(30 * time.Millisecond)
	close(rs.clearRelease)
	wg.Wait()

	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.overlap {
		t.Fatal("saveResume ran concurrently with resumeStore.Clear because saveMu was not held")
	}
}
