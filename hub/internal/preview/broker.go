package preview

import (
	"sync"

	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
)

type SourceKey struct {
	DeviceID string
	SourceID string
}

type Frame struct {
	DeviceID      string                      `json:"deviceId"`
	Header        protocol.PreviewFrameHeader `json:"header"`
	ReceivedAtUTC string                      `json:"receivedAtUtc"`
	Data          []byte                      `json:"-"`
}

type FrameMeta struct {
	DeviceID      string `json:"deviceId"`
	SourceID      string `json:"sourceId"`
	CapturedAtUTC string `json:"capturedAtUtc"`
	ReceivedAtUTC string `json:"receivedAtUtc"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Seq           uint64 `json:"seq"`
	MimeType      string `json:"mimeType"`
	Cleared       bool   `json:"cleared,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type Broker struct {
	mu           sync.RWMutex
	frames       map[SourceKey]*Frame
	subs         map[SourceKey]map[string]struct{} // viewerID set
	onSubChange  func(deviceID, sourceID string, subscribed bool)
	onFrameEvent func(meta FrameMeta)
}

func NewBroker(onSubChange func(deviceID, sourceID string, subscribed bool), onFrameEvent func(meta FrameMeta)) *Broker {
	return &Broker{
		frames:       make(map[SourceKey]*Frame),
		subs:         make(map[SourceKey]map[string]struct{}),
		onSubChange:  onSubChange,
		onFrameEvent: onFrameEvent,
	}
}

func (b *Broker) Subscribe(viewerID, deviceID, sourceID string) {
	key := SourceKey{DeviceID: deviceID, SourceID: sourceID}
	b.mu.Lock()
	set, ok := b.subs[key]
	if !ok {
		set = make(map[string]struct{})
		b.subs[key] = set
	}
	wasEmpty := len(set) == 0
	set[viewerID] = struct{}{}
	b.mu.Unlock()

	if wasEmpty && b.onSubChange != nil {
		b.onSubChange(deviceID, sourceID, true)
	}
}

func (b *Broker) Unsubscribe(viewerID, deviceID, sourceID string) {
	key := SourceKey{DeviceID: deviceID, SourceID: sourceID}
	b.mu.Lock()
	set, ok := b.subs[key]
	nowEmpty := false
	if ok {
		delete(set, viewerID)
		if len(set) == 0 {
			delete(b.subs, key)
			delete(b.frames, key) // Clear cache when nobody is subscribed
			nowEmpty = true
		}
	}
	b.mu.Unlock()

	if nowEmpty {
		if b.onSubChange != nil {
			b.onSubChange(deviceID, sourceID, false)
		}
		if b.onFrameEvent != nil {
			b.onFrameEvent(FrameMeta{DeviceID: deviceID, SourceID: sourceID, Cleared: true, Reason: "unsubscribed"})
		}
	}
}

func (b *Broker) UnsubscribeViewer(viewerID string) {
	b.mu.Lock()
	var emptied []SourceKey
	for key, set := range b.subs {
		if _, exists := set[viewerID]; exists {
			delete(set, viewerID)
			if len(set) == 0 {
				delete(b.subs, key)
				delete(b.frames, key)
				emptied = append(emptied, key)
			}
		}
	}
	b.mu.Unlock()

	for _, key := range emptied {
		if b.onSubChange != nil {
			b.onSubChange(key.DeviceID, key.SourceID, false)
		}
		if b.onFrameEvent != nil {
			b.onFrameEvent(FrameMeta{DeviceID: key.DeviceID, SourceID: key.SourceID, Cleared: true, Reason: "unsubscribed"})
		}
	}
}

func (b *Broker) ClearSource(deviceID, sourceID, reason string) {
	key := SourceKey{DeviceID: deviceID, SourceID: sourceID}
	b.mu.Lock()
	_, had := b.frames[key]
	delete(b.frames, key)
	b.mu.Unlock()

	if had && b.onFrameEvent != nil {
		b.onFrameEvent(FrameMeta{DeviceID: deviceID, SourceID: sourceID, Cleared: true, Reason: reason})
	}
}

func (b *Broker) ClearDevice(deviceID, reason string) {
	b.mu.Lock()
	var cleared []SourceKey
	for key := range b.frames {
		if key.DeviceID == deviceID {
			delete(b.frames, key)
			cleared = append(cleared, key)
		}
	}
	b.mu.Unlock()
	for _, k := range cleared {
		if b.onFrameEvent != nil {
			b.onFrameEvent(FrameMeta{DeviceID: k.DeviceID, SourceID: k.SourceID, Cleared: true, Reason: reason})
		}
	}
}

func (b *Broker) ActiveSourcesForDevice(deviceID string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []string
	for k, set := range b.subs {
		if k.DeviceID == deviceID && len(set) > 0 {
			out = append(out, k.SourceID)
		}
	}
	return out
}

func (b *Broker) PutFrame(deviceID string, hdr protocol.PreviewFrameHeader, data []byte) {
	key := SourceKey{DeviceID: deviceID, SourceID: hdr.SourceID}
	b.mu.Lock()
	// Ignore frames if nobody is subscribed
	if len(b.subs[key]) == 0 {
		b.mu.Unlock()
		return
	}
	now := protocol.NowUTC()
	cp := make([]byte, len(data))
	copy(cp, data)
	b.frames[key] = &Frame{
		DeviceID:      deviceID,
		Header:        hdr,
		ReceivedAtUTC: now,
		Data:          cp,
	}
	b.mu.Unlock()

	if b.onFrameEvent != nil {
		b.onFrameEvent(FrameMeta{
			DeviceID:      deviceID,
			SourceID:      hdr.SourceID,
			CapturedAtUTC: hdr.CapturedAtUTC,
			ReceivedAtUTC: now,
			Width:         hdr.Width,
			Height:        hdr.Height,
			Seq:           hdr.Seq,
			MimeType:      hdr.MimeType,
		})
	}
}

func (b *Broker) GetLatest(deviceID, sourceID string) *Frame {
	key := SourceKey{DeviceID: deviceID, SourceID: sourceID}
	b.mu.RLock()
	defer b.mu.RUnlock()
	f := b.frames[key]
	if f == nil {
		return nil
	}
	cp := *f
	return &cp
}

func (b *Broker) ListLatestMeta() []FrameMeta {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]FrameMeta, 0, len(b.frames))
	for _, f := range b.frames {
		out = append(out, FrameMeta{
			DeviceID:      f.DeviceID,
			SourceID:      f.Header.SourceID,
			CapturedAtUTC: f.Header.CapturedAtUTC,
			ReceivedAtUTC: f.ReceivedAtUTC,
			Width:         f.Header.Width,
			Height:        f.Header.Height,
			Seq:           f.Header.Seq,
			MimeType:      f.Header.MimeType,
		})
	}
	return out
}
