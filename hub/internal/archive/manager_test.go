package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
	"github.com/lumi-dock/lumi-dock/hub/internal/store"
)

func shaHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestArchiveResumableVerifyConflictSentinelAndSummaryTable(t *testing.T) {
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	nasDir := filepath.Join(tmp, "nas-mount")
	if err := os.MkdirAll(nasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinelName := ".lumi-dock-mounted"
	if err := st.UpsertArchiveTarget(&store.ArchiveTarget{
		TargetID:     "tgt_nas",
		Name:         "Studio NAS",
		Kind:         "nas",
		RootPath:     nasDir,
		SentinelFile: sentinelName,
	}); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(st, nil)

	// Without sentinel file, NAS must be marked unavailable
	tgt, _ := st.GetArchiveTarget("tgt_nas")
	if avail, reason := mgr.CheckTarget(tgt); avail || reason != "sentinel_missing" {
		t.Fatalf("expected sentinel_missing, got avail=%v reason=%s", avail, reason)
	}

	// Create session matching architecture.md 3-track scenario (T1: 2 segs, T2: start failed, T3: 1 seg)
	now := protocol.NowUTC()
	errMsg := "窗口已关闭"
	errCode := "source_missing"
	two := 2
	one := 1
	if err := st.CreateSession(&store.SessionRecord{
		SessionID: "sess_1",
		Name:      "测试录制",
		DirName:   "20261223-test",
		TargetID:  "tgt_nas",
		Status:    "archiving",
		CreatedAt: now,
		StartedAt: &now,
	}, []*store.TrackRecord{
		{TrackID: "trk_1", SessionID: "sess_1", DirName: "track-01", DeviceID: "dev_a", DeviceName: "A", SourceID: "src_1", SourceName: "S1", Label: "T1", RecordingStatus: "ended", ArchiveStatus: "awaiting_final_list", ExpectedSegmentCount: &two, FinalListReceived: true},
		{TrackID: "trk_2", SessionID: "sess_1", DirName: "track-02", DeviceID: "dev_a", DeviceName: "A", SourceID: "src_2", SourceName: "S2", Label: "T2", RecordingStatus: "failed", ArchiveStatus: "no_media", ErrorCode: &errCode, ErrorMessage: &errMsg},
		{TrackID: "trk_3", SessionID: "sess_1", DirName: "track-03", DeviceID: "dev_b", DeviceName: "B", SourceID: "src_3", SourceName: "S3", Label: "T3", RecordingStatus: "ended", ArchiveStatus: "awaiting_final_list", ExpectedSegmentCount: &one, FinalListReceived: true},
	}); err != nil {
		t.Fatal(err)
	}

	seg11 := bytes.Repeat([]byte("A1"), 1000)
	seg12 := bytes.Repeat([]byte("A2"), 1200)
	seg31 := bytes.Repeat([]byte("B1"), 900)

	for _, rec := range []*store.SegmentRecord{
		{SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_11", Sequence: 1, Ext: "mkv", SizeBytes: int64(len(seg11)), SHA256: shaHex(seg11), ExpectedByFinalList: true},
		{SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_12", Sequence: 2, Ext: "mkv", SizeBytes: int64(len(seg12)), SHA256: shaHex(seg12), ExpectedByFinalList: true},
		{SessionID: "sess_1", TrackID: "trk_3", SegmentID: "seg_31", Sequence: 1, Ext: "mkv", SizeBytes: int64(len(seg31)), SHA256: shaHex(seg31), ExpectedByFinalList: true},
	} {
		if err := st.UpsertSegmentMetadata(rec); err != nil {
			t.Fatal(err)
		}
	}

	// Attempt upload while NAS sentinel is missing -> must refuse without writing to mount dir
	initResp, err := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_11", Sequence: 1, Ext: "mkv",
		SizeBytes: int64(len(seg11)), SHA256: shaHex(seg11),
	})
	if err != nil || initResp.Status != "target_unavailable" {
		t.Fatalf("expected target_unavailable, got %+v err=%v", initResp, err)
	}
	if _, statErr := os.Stat(filepath.Join(nasDir, "lumi-dock")); !os.IsNotExist(statErr) {
		t.Fatalf("must not write into unmounted NAS directory")
	}

	// Mount NAS by creating sentinel file
	if err := os.WriteFile(filepath.Join(nasDir, sentinelName), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Upload seg_11 in two resumed chunks
	init1, err := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_11", Sequence: 1, Ext: "mkv",
		SizeBytes: int64(len(seg11)), SHA256: shaHex(seg11),
	})
	if err != nil || init1.Status != "in_progress" || init1.PersistedOffset != 0 {
		t.Fatalf("unexpected init1: %+v err=%v", init1, err)
	}
	chunkResp, err := mgr.WriteChunk(init1.UploadID, 0, bytes.NewReader(seg11[:700]))
	if err != nil || chunkResp.PersistedOffset != 700 {
		t.Fatalf("unexpected chunk1: %+v err=%v", chunkResp, err)
	}
	// Simulate client crash & resume: InitUpload must return persistedOffset=700!
	resume1, err := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_11", Sequence: 1, Ext: "mkv",
		SizeBytes: int64(len(seg11)), SHA256: shaHex(seg11),
	})
	if err != nil || resume1.UploadID != init1.UploadID || resume1.PersistedOffset != 700 {
		t.Fatalf("unexpected resume1: %+v err=%v", resume1, err)
	}
	chunkResp2, err := mgr.WriteChunk(resume1.UploadID, 700, bytes.NewReader(seg11[700:]))
	if err != nil || chunkResp2.PersistedOffset != int64(len(seg11)) {
		t.Fatalf("unexpected chunk2: %+v err=%v", chunkResp2, err)
	}
	comp1, err := mgr.CompleteUpload(resume1.UploadID)
	if err != nil || !comp1.Verified || comp1.Status != "verified" {
		t.Fatalf("unexpected complete1: %+v err=%v", comp1, err)
	}

	// Duplicate upload of seg_11 with SAME sha256 -> already_verified (idempotent!)
	dupResp, err := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_11", Sequence: 1, Ext: "mkv",
		SizeBytes: int64(len(seg11)), SHA256: shaHex(seg11),
	})
	if err != nil || dupResp.Status != "already_verified" {
		t.Fatalf("expected already_verified, got %+v err=%v", dupResp, err)
	}

	// Upload T3 seg_31 completely
	init3, _ := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_3", SegmentID: "seg_31", Sequence: 1, Ext: "mkv",
		SizeBytes: int64(len(seg31)), SHA256: shaHex(seg31),
	})
	_, _ = mgr.WriteChunk(init3.UploadID, 0, bytes.NewReader(seg31))
	_, _ = mgr.CompleteUpload(init3.UploadID)

	// Verify architecture.md intermediate table: 2 finished, 1 failed, 1 archived; T1 missing [2]
	m1, _, err := mgr.BuildSessionManifest("sess_1")
	if err != nil {
		t.Fatal(err)
	}
	if m1.Summary.FinishedTracks != 2 || m1.Summary.FailedTracks != 1 || m1.Summary.ArchivedTracks != 1 {
		t.Fatalf("unexpected summary: %+v", m1.Summary)
	}
	if m1.Tracks[0].ArchiveStatus != "missing_segments" || len(m1.Tracks[0].MissingSegmentSequences) != 1 || m1.Tracks[0].MissingSegmentSequences[0] != 2 {
		t.Fatalf("expected T1 missing [2], got %+v", m1.Tracks[0])
	}
	if m1.Tracks[2].ArchiveStatus != "archived" {
		t.Fatalf("expected T3 archived, got %+v", m1.Tracks[2])
	}

	// Now upload T1 seg_12 -> archivedTracks becomes 2, T2 failure preserved!
	init12, _ := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_12", Sequence: 2, Ext: "mkv",
		SizeBytes: int64(len(seg12)), SHA256: shaHex(seg12),
	})
	_, _ = mgr.WriteChunk(init12.UploadID, 0, bytes.NewReader(seg12))
	comp12, _ := mgr.CompleteUpload(init12.UploadID)
	if !comp12.Verified {
		t.Fatalf("expected seg_12 verified: %+v", comp12)
	}

	m2, _, _ := mgr.BuildSessionManifest("sess_1")
	if m2.Summary.ArchivedTracks != 2 || m2.Summary.FailedTracks != 1 || m2.Status != "completed_with_issues" {
		t.Fatalf("unexpected final summary/status: summary=%+v status=%s", m2.Summary, m2.Status)
	}

	// Conflicting upload of seg_11 with DIFFERENT content -> conflict & preserves existing file!
	tampered := bytes.Repeat([]byte("XX"), 1000)
	confResp, err := mgr.InitUpload(protocol.UploadInitRequest{
		SessionID: "sess_1", TrackID: "trk_1", SegmentID: "seg_11", Sequence: 1, Ext: "mkv",
		SizeBytes: int64(len(tampered)), SHA256: shaHex(tampered),
	})
	if err != nil || confResp.Status != "conflict" {
		t.Fatalf("expected conflict, got %+v err=%v", confResp, err)
	}
	diskBytes, err := os.ReadFile(filepath.Join(nasDir, "lumi-dock", "20261223-test", "track-01", "001.mkv"))
	if err != nil || !bytes.Equal(diskBytes, seg11) {
		t.Fatalf("existing verified file must not be overwritten on conflict")
	}
}
