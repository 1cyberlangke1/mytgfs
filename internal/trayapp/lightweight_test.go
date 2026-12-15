package trayapp

// 轻量模式控制器与主窗口懒重建/防白屏显窗的 -race 单元测试。

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeMainWindow struct {
	mu      sync.Mutex
	url     string
	hidden  bool
	shows   int
	focuses int
	hides   int
	closes  int
	setURLs []string
	onClose func()
}

func (f *fakeMainWindow) Show() {
	f.mu.Lock()
	f.shows++
	f.hidden = false
	f.mu.Unlock()
}

func (f *fakeMainWindow) Focus() {
	f.mu.Lock()
	f.focuses++
	f.mu.Unlock()
}

func (f *fakeMainWindow) Hide() {
	f.mu.Lock()
	f.hides++
	f.hidden = true
	f.mu.Unlock()
}

func (f *fakeMainWindow) SetURL(u string) {
	f.mu.Lock()
	f.url = u
	f.setURLs = append(f.setURLs, u)
	f.mu.Unlock()
}

func (f *fakeMainWindow) Close() {
	f.mu.Lock()
	f.closes++
	cb := f.onClose
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (f *fakeMainWindow) counts() (shows, focuses, hides, closes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shows, f.focuses, f.hides, f.closes
}

func TestLightweightControllerTimerDestroysWindow(t *testing.T) {
	fired := make(chan struct{}, 1)
	ctrl := newLightweightController(25*time.Millisecond, func() bool { return true }, func() {
		fired <- struct{}{}
	})
	defer ctrl.Close()

	ctrl.OnHidden()
	select {
	case <-fired:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected lightweight timer to fire after hide")
	}
}

func TestLightweightControllerReopenBeforeTimeoutCancelsDestroy(t *testing.T) {
	var calls atomic.Int32
	ctrl := newLightweightController(60*time.Millisecond, func() bool { return true }, func() {
		calls.Add(1)
	})
	defer ctrl.Close()

	ctrl.OnHidden()
	time.Sleep(20 * time.Millisecond)
	ctrl.OnShow()
	time.Sleep(100 * time.Millisecond)

	if got := calls.Load(); got != 0 {
		t.Fatalf("destroy fired %d times after OnShow, want 0", got)
	}
}

func TestLightweightControllerToggleOffCancelsTimer(t *testing.T) {
	var enabled atomic.Bool
	enabled.Store(true)
	var calls atomic.Int32
	ctrl := newLightweightController(60*time.Millisecond, enabled.Load, func() {
		calls.Add(1)
	})
	defer ctrl.Close()

	ctrl.OnHidden()
	time.Sleep(20 * time.Millisecond)
	enabled.Store(false)
	ctrl.OnSettingChanged(false)
	time.Sleep(100 * time.Millisecond)

	if got := calls.Load(); got != 0 {
		t.Fatalf("destroy fired %d times after toggle off, want 0", got)
	}
}

func TestLightweightControllerToggleOnWhileHiddenArmsTimer(t *testing.T) {
	var enabled atomic.Bool
	enabled.Store(false)
	fired := make(chan struct{}, 1)
	ctrl := newLightweightController(25*time.Millisecond, enabled.Load, func() {
		fired <- struct{}{}
	})
	defer ctrl.Close()

	ctrl.OnHidden()
	time.Sleep(50 * time.Millisecond)
	select {
	case <-fired:
		t.Fatal("timer should not fire while disabled")
	default:
	}

	enabled.Store(true)
	ctrl.OnSettingChanged(true)
	select {
	case <-fired:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected timer to fire after toggling lightweight mode ON while hidden")
	}
}

func TestRevealGateReadyAndFallbackAndStop(t *testing.T) {
	t.Run("ready triggers before fallback", func(t *testing.T) {
		var calls atomic.Int32
		g := newRevealGate(120*time.Millisecond, func() { calls.Add(1) })
		g.Trigger()
		g.Trigger()
		time.Sleep(160 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("reveal calls = %d, want 1", got)
		}
	})

	t.Run("fallback triggers when ready never arrives", func(t *testing.T) {
		done := make(chan struct{}, 1)
		var calls atomic.Int32
		g := newRevealGate(25*time.Millisecond, func() {
			calls.Add(1)
			done <- struct{}{}
		})
		defer g.Stop()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected fallback reveal to fire")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("reveal calls = %d, want 1", got)
		}
	})

	t.Run("stop prevents fallback", func(t *testing.T) {
		var calls atomic.Int32
		g := newRevealGate(30*time.Millisecond, func() { calls.Add(1) })
		g.Stop()
		time.Sleep(80 * time.Millisecond)
		if got := calls.Load(); got != 0 {
			t.Fatalf("reveal calls after Stop = %d, want 0", got)
		}
	})
}

func TestTrayRuntimeDestroyAndLazyRecreateShowAndOpenVolume(t *testing.T) {
	origFree := freeOSMemory
	var freeCalls atomic.Int32
	freeOSMemory = func() { freeCalls.Add(1) }
	t.Cleanup(func() { freeOSMemory = origFree })

	var pruneCalls atomic.Int32
	var created []*fakeMainWindow
	var createdMu sync.Mutex
	var unhookCalls atomic.Int32

	initialWin := &fakeMainWindow{url: "/"}
	rt := &trayRuntime{
		win: initialWin,
		winUnhook: func() {
			unhookCalls.Add(1)
		},
		onIdlePrune: func() {
			pruneCalls.Add(1)
		},
		revealFallback: 30 * time.Millisecond,
	}
	rt.winVisible.Store(true)

	var lwEnabled atomic.Bool
	lwEnabled.Store(true)
	destroyedCh := make(chan struct{}, 4)
	rt.lightweight = newLightweightController(25*time.Millisecond, lwEnabled.Load, func() {
		rt.destroyWindowForLightweight()
		destroyedCh <- struct{}{}
	})
	defer rt.lightweight.Close()

	rt.createWinFn = func(targetURL string, hidden bool) (windowHandle, func()) {
		w := &fakeMainWindow{url: targetURL, hidden: hidden}
		gate := newRevealGate(rt.revealFallback, func() {
			rt.winMu.Lock()
			same := rt.win == w && rt.winVisible.Load()
			rt.winMu.Unlock()
			if same {
				w.Show()
				w.Focus()
			}
		})
		createdMu.Lock()
		created = append(created, w)
		createdMu.Unlock()
		return w, func() {
			gate.Stop()
			unhookCalls.Add(1)
		}
	}

	// 1. Hide window -> lightweight timer fires -> unhook + Close + prune + FreeOSMemory
	rt.handleWindowHidden(initialWin)
	select {
	case <-destroyedCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected initial window to be destroyed after lightweight delay")
	}

	_, _, hides, closes := initialWin.counts()
	if hides != 1 || closes != 1 {
		t.Fatalf("initialWin hides=%d closes=%d, want 1, 1", hides, closes)
	}
	if unhookCalls.Load() != 1 {
		t.Fatalf("unhookCalls = %d, want 1", unhookCalls.Load())
	}
	if freeCalls.Load() != 1 {
		t.Fatalf("freeOSMemory calls = %d, want 1", freeCalls.Load())
	}
	if pruneCalls.Load() < 2 {
		t.Fatalf("pruneCalls = %d, want >= 2 (hide + destroy)", pruneCalls.Load())
	}

	// 2. showWindow() lazily recreates window with Hidden: true and target URL "/",
	//    then reveals via fallback timer without blank flash.
	rt.showWindow()
	createdMu.Lock()
	if len(created) != 1 {
		createdMu.Unlock()
		t.Fatalf("created windows = %d, want 1", len(created))
	}
	recreated1 := created[0]
	createdMu.Unlock()
	if recreated1.url != "/" {
		t.Fatalf("recreated1 url = %q, want /", recreated1.url)
	}
	// Immediately after lazy recreate, Show() is deferred until ready/fallback.
	time.Sleep(80 * time.Millisecond)
	shows, focuses, _, _ := recreated1.counts()
	if shows != 1 || focuses != 1 {
		t.Fatalf("recreated1 after fallback shows=%d focuses=%d, want 1, 1", shows, focuses)
	}

	// 3. Hide recreated1 -> destroy again -> openVolume("photos") lazily recreates at volumeURL("photos")
	rt.handleWindowHidden(recreated1)
	select {
	case <-destroyedCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected recreated1 to be destroyed")
	}

	rt.openVolume("photos")
	createdMu.Lock()
	if len(created) != 2 {
		createdMu.Unlock()
		t.Fatalf("created windows = %d, want 2", len(created))
	}
	recreated2 := created[1]
	createdMu.Unlock()
	wantURL := volumeURL("photos")
	if recreated2.url != wantURL {
		t.Fatalf("recreated2 url = %q, want %q", recreated2.url, wantURL)
	}
	time.Sleep(80 * time.Millisecond)
	shows, focuses, _, _ = recreated2.counts()
	if shows != 1 || focuses != 1 {
		t.Fatalf("recreated2 shows=%d focuses=%d, want 1, 1", shows, focuses)
	}

	// 4. openVolume while window still exists reuses window and calls SetURL
	rt.openVolume("docs")
	createdMu.Lock()
	if len(created) != 2 {
		createdMu.Unlock()
		t.Fatalf("openVolume on live window should not recreate, got %d windows", len(created))
	}
	createdMu.Unlock()
	recreated2.mu.Lock()
	gotURL := recreated2.url
	recreated2.mu.Unlock()
	if gotURL != volumeURL("docs") {
		t.Fatalf("recreated2 url after SetURL = %q, want %q", gotURL, volumeURL("docs"))
	}
}

func TestLightweightConcurrentSafety(t *testing.T) {
	origFree := freeOSMemory
	freeOSMemory = func() {}
	t.Cleanup(func() { freeOSMemory = origFree })

	var lwEnabled atomic.Bool
	lwEnabled.Store(true)

	rt := &trayRuntime{
		onIdlePrune:    func() {},
		revealFallback: 5 * time.Millisecond,
	}
	rt.createWinFn = func(targetURL string, hidden bool) (windowHandle, func()) {
		w := &fakeMainWindow{url: targetURL, hidden: hidden}
		g := newRevealGate(rt.revealFallback, func() {
			rt.winMu.Lock()
			same := rt.win == w && rt.winVisible.Load()
			rt.winMu.Unlock()
			if same {
				w.Show()
				w.Focus()
			}
		})
		return w, g.Stop
	}
	rt.win, rt.winUnhook = rt.createMainWindow("/", false)
	rt.winVisible.Store(true)
	rt.lightweight = newLightweightController(5*time.Millisecond, lwEnabled.Load, rt.destroyWindowForLightweight)
	defer rt.lightweight.Close()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 25 {
				switch (id + j) % 5 {
				case 0:
					rt.winMu.Lock()
					w := rt.win
					rt.winMu.Unlock()
					rt.handleWindowHidden(w)
				case 1:
					rt.showWindow()
				case 2:
					rt.openVolume("volA")
				case 3:
					on := j%2 == 0
					lwEnabled.Store(on)
					rt.lightweight.OnSettingChanged(on)
				case 4:
					rt.destroyWindowForLightweight()
				}
				time.Sleep(time.Millisecond)
			}
		}(i)
	}
	wg.Wait()
}
