package preview

import (
	"testing"

	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
)

func TestPreviewSubscriptionRefCountAndCacheClear(t *testing.T) {
	var subEvents []bool
	var cleared int
	b := NewBroker(
		func(deviceID, sourceID string, subscribed bool) {
			subEvents = append(subEvents, subscribed)
		},
		func(meta FrameMeta) {
			if meta.Cleared {
				cleared++
			}
		},
	)

	// Unsubscribed frames are dropped
	b.PutFrame("dev1", protocol.PreviewFrameHeader{SourceID: "src1", Seq: 1, MimeType: "image/jpeg"}, []byte("jpg1"))
	if b.GetLatest("dev1", "src1") != nil {
		t.Fatal("expected frame dropped when unsubscribed")
	}

	// Two viewers subscribe -> only one start signal sent to Agent
	b.Subscribe("v1", "dev1", "src1")
	b.Subscribe("v2", "dev1", "src1")
	if len(subEvents) != 1 || !subEvents[0] {
		t.Fatalf("expected single subscribe=true transition, got %+v", subEvents)
	}

	b.PutFrame("dev1", protocol.PreviewFrameHeader{SourceID: "src1", Seq: 2, MimeType: "image/jpeg"}, []byte("jpg2"))
	if f := b.GetLatest("dev1", "src1"); f == nil || f.Header.Seq != 2 {
		t.Fatalf("expected frame seq 2, got %+v", f)
	}

	// First viewer leaves -> still subscribed
	b.UnsubscribeViewer("v1")
	if len(subEvents) != 1 || b.GetLatest("dev1", "src1") == nil {
		t.Fatal("frame should remain while second viewer is active")
	}

	// Last viewer leaves -> stop signal sent and cache cleared
	b.UnsubscribeViewer("v2")
	if len(subEvents) != 2 || subEvents[1] != false {
		t.Fatalf("expected unsubscribe transition, got %+v", subEvents)
	}
	if b.GetLatest("dev1", "src1") != nil || cleared == 0 {
		t.Fatal("cache must be cleared when last viewer unsubscribes")
	}
}
