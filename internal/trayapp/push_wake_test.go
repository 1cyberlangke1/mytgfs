package trayapp

import (
	"testing"

	"mytgfs/internal/app"
	"mytgfs/internal/push"
)

// TestHandlePushTopicProgressDoesNotWakeSync verifies TopicProgress does not trigger wakeAllSync.
func TestHandlePushTopicProgressDoesNotWakeSync(t *testing.T) {
	reg := app.NewVolumeRegistry[*trayVolume]()
	wake := make(chan struct{}, 1)
	reg.Put("vol1", &trayVolume{name: "vol1", wake: wake})

	rt := &trayRuntime{reg: reg}
	rt.handlePushTopic(push.TopicProgress)

	select {
	case <-wake:
		t.Fatal("TopicProgress should not wake autosync")
	default:
	}

	rt.handlePushTopic(push.TopicConfig)
	select {
	case <-wake:
	default:
		t.Fatal("TopicConfig should wake autosync")
	}
}
