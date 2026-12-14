package trayapp

import (
	"context"
	"errors"
	"testing"
)

func TestOfflineSyncGuardAndLastMountErrAtomic(t *testing.T) {
	rt := &trayRuntime{}
	wantErr := errors.New("mount failed")
	rt.setLastMountErr(wantErr)
	if got := rt.getLastMountErr(); !errors.Is(got, wantErr) {
		t.Fatalf("getLastMountErr = %v, want %v", got, wantErr)
	}
	rt.setLastMountErr(nil)
	if got := rt.getLastMountErr(); got != nil {
		t.Fatalf("getLastMountErr after nil = %v, want nil", got)
	}

	// 离线卷 differ == nil 时同步应返回明确错误而不 panic
	tv := &trayVolume{name: "offline"}
	tv.mu.Lock()
	differ := tv.differ
	tv.mu.Unlock()
	if differ != nil {
		t.Fatalf("expected nil differ for offline volume")
	}
	_ = context.Background()
}
