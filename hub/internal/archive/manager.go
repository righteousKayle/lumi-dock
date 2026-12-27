package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/lumi-dock/lumi-dock/hub/internal/protocol"
	"github.com/lumi-dock/lumi-dock/hub/internal/store"
)

const DefaultChunkSizeBytes int64 = 4 * 1024 * 1024 // 4 MiB

var unsafeDirChars = regexp.MustCompile(`[^a-zA-Z0-9\p{Han}_-]+`)

func SanitizeDirComponent(name, fallback string) string {
	cleaned := strings.TrimSpace(unsafeDirChars.ReplaceAllString(name, "-"))
	cleaned = strings.Trim(cleaned, "-_")
	if cleaned == "" {
		return fallback
	}
	if len([]rune(cleaned)) > 48 {
		cleaned = string([]rune(cleaned)[:48])
	}
	return cleaned
}

type Manager struct {
	st        *store.Store
	mu        sync.Mutex
	uploadMu  map[string]*sync.Mutex
	onUpdated func(sessionID string)
}

func NewManager(st *store.Store, onUpdated func(sessionID string)) *Manager {
	return &Manager{
		st:        st,
		uploadMu:  make(map[string]*sync.Mutex),
		onUpdated: onUpdated,
	}
}

func (m *Manager) lockUpload(uploadID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.uploadMu[uploadID]
	if !ok {
		l = &sync.Mutex{}
		m.uploadMu[uploadID] = l
	}
	return l
}

func (m *Manager) CheckTarget(t *store.ArchiveTarget) (bool, string) {
	if t == nil {
		return false, "target_not_found"
	}
	info, err := os.Stat(t.RootPath)
	if err != nil {
		if t.Kind == "nas" {
			return false, "mount_unavailable"
		}
		if mkErr := os.MkdirAll(t.RootPath, 0o755); mkErr != nil {
			return false, "path_not_writable"
		}
		info, err = os.Stat(t.RootPath)
		if err != nil {
			return false, "path_unavailable"
		}
	}
	if !info.IsDir() {
		return false, "not_a_directory"
	}
	// Sentinel file prevents writing into local mountpoint directory when NAS is unmounted!
	if t.SentinelFile != "" {
		sentinelPath := filepath.Join(t.RootPath, t.SentinelFile)
		if _, err := os.Stat(sentinelPath); err != nil {
			return false, "sentinel_missing"
		}
	}
	return true, ""
}

func (m *Manager) ListTargetSummaries() ([]protocol.TargetSummary, error) {
	targets, err := m.st.ListArchiveTargets()
	if err != nil {
		return nil, err
	}
	out := make([]protocol.TargetSummary, 0, len(targets))
	for _, t := range targets {
		avail, reason := m.CheckTarget(t)
		var rPtr *string
		if !avail {
			r := reason
			rPtr = &r
		}
		out = append(out, protocol.TargetSummary{
			TargetID:          t.TargetID,
			Name:              t.Name,
			Kind:              t.Kind,
			Available:         avail,
			UnavailableReason: rPtr,
		})
	}
	return out, nil
}

func (m *Manager) SessionProjectDir(t *store.ArchiveTarget, sess *store.SessionRecord) string {
	return filepath.Join(t.RootPath, "lumi-dock", sess.DirName)
}

func (m *Manager) InitUpload(req protocol.UploadInitRequest) (*protocol.UploadInitResponse, error) {
	sess, err := m.st.GetSession(req.SessionID)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, fmt.Errorf("session %s not found", req.SessionID)
	}
	tr, err := m.st.GetTrack(req.TrackID)
	if err != nil {
		return nil, err
	}
	if tr == nil || tr.SessionID != req.SessionID {
		return nil, fmt.Errorf("track %s not found in session %s", req.TrackID, req.SessionID)
	}
	target, err := m.st.GetArchiveTarget(sess.TargetID)
	if err != nil {
		return nil, err
	}
	if avail, reason := m.CheckTarget(target); !avail {
		return &protocol.UploadInitResponse{
			Status:          "target_unavailable",
			PersistedOffset: 0,
			ChunkSizeBytes:  DefaultChunkSizeBytes,
			Error:           &reason,
		}, nil
	}

	// Check existing segment for idempotency or conflict
	existingSeg, err := m.st.GetSegment(req.SessionID, req.TrackID, req.SegmentID)
	if err != nil {
		return nil, err
	}
	if existingSeg != nil && existingSeg.Verified {
		if strings.EqualFold(existingSeg.SHA256, req.SHA256) && existingSeg.SizeBytes == req.SizeBytes {
			return &protocol.UploadInitResponse{
				UploadID:        "already_verified",
				Status:          "already_verified",
				PersistedOffset: req.SizeBytes,
				ChunkSizeBytes:  DefaultChunkSizeBytes,
				RelativePath:    existingSeg.RelativePath,
			}, nil
		}
		errMsg := fmt.Sprintf("segment %s already verified with different sha256 (%s vs %s); preserving existing file", req.SegmentID, existingSeg.SHA256, req.SHA256)
		_ = m.st.MarkSegmentConflict(req.SessionID, req.TrackID, req.SegmentID, errMsg)
		_ = m.RecomputeSessionAndWriteManifests(req.SessionID)
		return &protocol.UploadInitResponse{
			UploadID:        "conflict",
			Status:          "conflict",
			PersistedOffset: 0,
			ChunkSizeBytes:  DefaultChunkSizeBytes,
			RelativePath:    existingSeg.RelativePath,
			Error:           &errMsg,
		}, nil
	}

	// Ensure segment metadata row exists
	if existingSeg == nil {
		ext := strings.TrimPrefix(req.Ext, ".")
		if ext == "" {
			ext = "mkv"
		}
		_ = m.st.UpsertSegmentMetadata(&store.SegmentRecord{
			SessionID:  req.SessionID,
			TrackID:    req.TrackID,
			SegmentID:  req.SegmentID,
			Sequence:   req.Sequence,
			Ext:        ext,
			SizeBytes:  req.SizeBytes,
			SHA256:     strings.ToLower(req.SHA256),
			StartedAt:  req.StartedAtUTC,
			EndedAt:    req.EndedAtUTC,
			DurationMs: req.DurationMs,
		})
	} else if !strings.EqualFold(existingSeg.SHA256, req.SHA256) && existingSeg.SHA256 != "" {
		errMsg := fmt.Sprintf("segment %s sha256 conflicts with expected metadata (%s vs %s)", req.SegmentID, existingSeg.SHA256, req.SHA256)
		_ = m.st.MarkSegmentConflict(req.SessionID, req.TrackID, req.SegmentID, errMsg)
		_ = m.RecomputeSessionAndWriteManifests(req.SessionID)
		return &protocol.UploadInitResponse{
			UploadID:        "conflict",
			Status:          "conflict",
			PersistedOffset: 0,
			ChunkSizeBytes:  DefaultChunkSizeBytes,
			Error:           &errMsg,
		}, nil
	}

	// Resume existing in-progress upload if present
	existingUpload, err := m.st.GetUploadBySegment(req.SessionID, req.TrackID, req.SegmentID)
	if err != nil {
		return nil, err
	}
	if existingUpload != nil {
		if !strings.EqualFold(existingUpload.SHA256, req.SHA256) || existingUpload.SizeBytes != req.SizeBytes {
			errMsg := fmt.Sprintf("upload conflict for segment %s: different sha256 or size", req.SegmentID)
			_ = m.st.MarkSegmentConflict(req.SessionID, req.TrackID, req.SegmentID, errMsg)
			_ = m.RecomputeSessionAndWriteManifests(req.SessionID)
			return &protocol.UploadInitResponse{
				UploadID:        existingUpload.UploadID,
				Status:          "conflict",
				PersistedOffset: existingUpload.PersistedOffset,
				ChunkSizeBytes:  DefaultChunkSizeBytes,
				Error:           &errMsg,
			}, nil
		}
		// Check actual temp file size on disk
		var diskSize int64
		if info, statErr := os.Stat(existingUpload.TempPath); statErr == nil {
			diskSize = info.Size()
		} else {
			_ = os.MkdirAll(filepath.Dir(existingUpload.TempPath), 0o755)
			f, fErr := os.Create(existingUpload.TempPath)
			if fErr != nil {
				return nil, fErr
			}
			_ = f.Close()
			diskSize = 0
		}
		if diskSize != existingUpload.PersistedOffset {
			_ = m.st.UpdateUploadProgress(existingUpload.UploadID, diskSize, "in_progress")
			existingUpload.PersistedOffset = diskSize
		}
		return &protocol.UploadInitResponse{
			UploadID:        existingUpload.UploadID,
			Status:          "in_progress",
			PersistedOffset: existingUpload.PersistedOffset,
			ChunkSizeBytes:  DefaultChunkSizeBytes,
		}, nil
	}

	// Create new temp upload file under target staging directory
	projDir := m.SessionProjectDir(target, sess)
	tmpDir := filepath.Join(projDir, ".uploads")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, err
	}
	uploadID := protocol.NewID("upl")
	tempPath := filepath.Join(tmpDir, uploadID+".part")
	f, err := os.Create(tempPath)
	if err != nil {
		return nil, err
	}
	_ = f.Close()

	now := protocol.NowUTC()
	ext := strings.TrimPrefix(req.Ext, ".")
	if ext == "" {
		ext = "mkv"
	}
	rec := &store.UploadRecord{
		UploadID:        uploadID,
		SessionID:       req.SessionID,
		TrackID:         req.TrackID,
		SegmentID:       req.SegmentID,
		Sequence:        req.Sequence,
		Ext:             ext,
		SizeBytes:       req.SizeBytes,
		SHA256:          strings.ToLower(req.SHA256),
		TempPath:        tempPath,
		PersistedOffset: 0,
		Status:          "in_progress",
		StartedAt:       req.StartedAtUTC,
		EndedAt:         req.EndedAtUTC,
		DurationMs:      req.DurationMs,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := m.st.CreateUpload(rec); err != nil {
		return nil, err
	}
	return &protocol.UploadInitResponse{
		UploadID:        uploadID,
		Status:          "in_progress",
		PersistedOffset: 0,
		ChunkSizeBytes:  DefaultChunkSizeBytes,
	}, nil
}

var (
	ErrOffsetMismatch    = errors.New("upload offset mismatch")
	ErrTargetUnavailable = errors.New("archive target unavailable")
	ErrUploadNotFound    = errors.New("upload not found")
)

func (m *Manager) WriteChunk(uploadID string, offset int64, r io.Reader) (*protocol.UploadChunkResponse, error) {
	l := m.lockUpload(uploadID)
	l.Lock()
	defer l.Unlock()

	u, err := m.st.GetUpload(uploadID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, ErrUploadNotFound
	}
	sess, err := m.st.GetSession(u.SessionID)
	if err != nil || sess == nil {
		return nil, fmt.Errorf("session not found")
	}
	target, err := m.st.GetArchiveTarget(sess.TargetID)
	if err != nil {
		return nil, err
	}
	if avail, _ := m.CheckTarget(target); !avail {
		return nil, ErrTargetUnavailable
	}

	// Verify actual file offset
	info, err := os.Stat(u.TempPath)
	if err != nil {
		return nil, err
	}
	currentOffset := info.Size()
	if offset != currentOffset {
		return &protocol.UploadChunkResponse{
			UploadID:        uploadID,
			PersistedOffset: currentOffset,
		}, ErrOffsetMismatch
	}

	f, err := os.OpenFile(u.TempPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	n, writeErr := io.Copy(f, r)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil {
		return nil, writeErr
	}
	if syncErr != nil {
		return nil, syncErr
	}
	if closeErr != nil {
		return nil, closeErr
	}

	newOffset := currentOffset + n
	if err := m.st.UpdateUploadProgress(uploadID, newOffset, "in_progress"); err != nil {
		return nil, err
	}
	return &protocol.UploadChunkResponse{
		UploadID:        uploadID,
		PersistedOffset: newOffset,
	}, nil
}

func (m *Manager) CompleteUpload(uploadID string) (*protocol.UploadCompleteResponse, error) {
	l := m.lockUpload(uploadID)
	l.Lock()
	defer l.Unlock()

	u, err := m.st.GetUpload(uploadID)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, ErrUploadNotFound
	}
	sess, err := m.st.GetSession(u.SessionID)
	if err != nil || sess == nil {
		return nil, fmt.Errorf("session not found")
	}
	tr, err := m.st.GetTrack(u.TrackID)
	if err != nil || tr == nil {
		return nil, fmt.Errorf("track not found")
	}
	target, err := m.st.GetArchiveTarget(sess.TargetID)
	if err != nil {
		return nil, err
	}
	if avail, reason := m.CheckTarget(target); !avail {
		return &protocol.UploadCompleteResponse{
			UploadID: uploadID,
			Status:   "target_unavailable",
			Verified: false,
			Error:    &reason,
		}, nil
	}

	// Re-check if already verified
	seg, err := m.st.GetSegment(u.SessionID, u.TrackID, u.SegmentID)
	if err != nil {
		return nil, err
	}
	if seg != nil && seg.Verified {
		if strings.EqualFold(seg.SHA256, u.SHA256) && seg.SizeBytes == u.SizeBytes {
			return &protocol.UploadCompleteResponse{
				UploadID:     uploadID,
				Status:       "already_verified",
				Verified:     true,
				RelativePath: seg.RelativePath,
				SHA256:       &seg.SHA256,
			}, nil
		}
		errMsg := "existing verified segment differs in content; refusing overwrite"
		_ = m.st.MarkSegmentConflict(u.SessionID, u.TrackID, u.SegmentID, errMsg)
		_ = m.RecomputeSessionAndWriteManifests(u.SessionID)
		return &protocol.UploadCompleteResponse{
			UploadID:     uploadID,
			Status:       "conflict",
			Verified:     false,
			RelativePath: seg.RelativePath,
			Error:        &errMsg,
		}, nil
	}

	// Verify size + SHA-256 of temp file
	f, err := os.Open(u.TempPath)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	written, err := io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	actualHash := hex.EncodeToString(h.Sum(nil))
	if written != u.SizeBytes || !strings.EqualFold(actualHash, u.SHA256) {
		errMsg := fmt.Sprintf("verification failed: expected size=%d sha256=%s, got size=%d sha256=%s", u.SizeBytes, u.SHA256, written, actualHash)
		// Truncate corrupted temp file so next resume starts clean
		_ = os.Truncate(u.TempPath, 0)
		_ = m.st.UpdateUploadProgress(uploadID, 0, "checksum_mismatch")
		return &protocol.UploadCompleteResponse{
			UploadID: uploadID,
			Status:   "checksum_mismatch",
			Verified: false,
			SHA256:   &actualHash,
			Error:    &errMsg,
		}, nil
	}

	// Publish atomically into lumi-dock/<sessionDir>/<trackDir>/<001.ext>
	projDir := m.SessionProjectDir(target, sess)
	trackDir := filepath.Join(projDir, tr.DirName)
	if err := os.MkdirAll(trackDir, 0o755); err != nil {
		return nil, err
	}
	fileName := fmt.Sprintf("%03d.%s", u.Sequence, u.Ext)
	finalPath := filepath.Join(trackDir, fileName)
	relPath := filepath.ToSlash(filepath.Join(tr.DirName, fileName))

	// Never overwrite a conflicting file already on disk
	if _, statErr := os.Stat(finalPath); statErr == nil {
		existingHash, hashErr := hashFile(finalPath)
		if hashErr == nil && !strings.EqualFold(existingHash, actualHash) {
			errMsg := fmt.Sprintf("destination file %s already exists with different content (%s)", relPath, existingHash)
			_ = m.st.MarkSegmentConflict(u.SessionID, u.TrackID, u.SegmentID, errMsg)
			_ = m.RecomputeSessionAndWriteManifests(u.SessionID)
			return &protocol.UploadCompleteResponse{
				UploadID:     uploadID,
				Status:       "conflict",
				Verified:     false,
				RelativePath: &relPath,
				Error:        &errMsg,
			}, nil
		}
		// Identical file already present
		_ = os.Remove(u.TempPath)
	} else {
		if err := os.Rename(u.TempPath, finalPath); err != nil {
			return nil, err
		}
	}

	if err := m.st.MarkSegmentVerified(u.SessionID, u.TrackID, u.SegmentID, relPath); err != nil {
		return nil, err
	}
	if err := m.st.UpdateUploadProgress(uploadID, u.SizeBytes, "verified"); err != nil {
		return nil, err
	}
	_ = m.RecomputeSessionAndWriteManifests(u.SessionID)
	if m.onUpdated != nil {
		m.onUpdated(u.SessionID)
	}

	return &protocol.UploadCompleteResponse{
		UploadID:     uploadID,
		Status:       "verified",
		Verified:     true,
		RelativePath: &relPath,
		SHA256:       &actualHash,
	}, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RecomputeSessionAndWriteManifests recalculates every track's archiveStatus, session status, and atomically writes session.json + markers.json if target is available.
func (m *Manager) RecomputeSessionAndWriteManifests(sessionID string) error {
	manifest, markers, err := m.BuildSessionManifest(sessionID)
	if err != nil || manifest == nil {
		return err
	}

	sess, err := m.st.GetSession(sessionID)
	if err != nil || sess == nil {
		return err
	}
	target, err := m.st.GetArchiveTarget(sess.TargetID)
	if err != nil || target == nil {
		return nil
	}
	if avail, _ := m.CheckTarget(target); !avail {
		return nil
	}

	projDir := m.SessionProjectDir(target, sess)
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		return err
	}
	if err := writeJSONAtomic(filepath.Join(projDir, "session.json"), manifest); err != nil {
		return err
	}
	if err := writeJSONAtomic(filepath.Join(projDir, "markers.json"), markers); err != nil {
		return err
	}
	return nil
}

func (m *Manager) BuildSessionManifest(sessionID string) (*protocol.SessionManifest, *protocol.MarkersManifest, error) {
	sess, err := m.st.GetSession(sessionID)
	if err != nil || sess == nil {
		return nil, nil, err
	}
	target, _ := m.st.GetArchiveTarget(sess.TargetID)
	tInfo := protocol.ManifestArchiveTarget{TargetID: sess.TargetID, Name: sess.TargetID, Kind: "local"}
	if target != nil {
		tInfo.Name = target.Name
		tInfo.Kind = target.Kind
	}

	tracks, err := m.st.ListSessionTracks(sessionID)
	if err != nil {
		return nil, nil, err
	}
	allAnomalies, err := m.st.ListSessionAnomalies(sessionID)
	if err != nil {
		return nil, nil, err
	}
	clockSamplesMap, err := m.st.ListClockSamples(sessionID)
	if err != nil {
		return nil, nil, err
	}
	markerRecords, err := m.st.ListMarkers(sessionID)
	if err != nil {
		return nil, nil, err
	}

	summary := protocol.SessionSummary{TotalTracks: len(tracks)}
	manifestTracks := make([]protocol.ManifestTrack, 0, len(tracks))
	deviceNames := map[string]string{}

	anyActive := false
	anyIssues := false

	for _, tr := range tracks {
		deviceNames[tr.DeviceID] = tr.DeviceName
		segs, err := m.st.ListTrackSegments(sessionID, tr.TrackID)
		if err != nil {
			return nil, nil, err
		}

		// Compute archive status according to architecture.md rules
		verifiedCount := 0
		hasConflict := false
		expectedSeqs := []int{}
		verifiedSeqs := map[int]bool{}
		mSegs := make([]protocol.ManifestSegment, 0, len(segs))

		for _, s := range segs {
			if s.Verified {
				verifiedCount++
				verifiedSeqs[s.Sequence] = true
			}
			if s.ConflictError != nil && *s.ConflictError != "" {
				hasConflict = true
			}
			if s.ExpectedByFinalList {
				expectedSeqs = append(expectedSeqs, s.Sequence)
			}
			mSegs = append(mSegs, protocol.ManifestSegment{
				SegmentID:     s.SegmentID,
				Sequence:      s.Sequence,
				RelativePath:  s.RelativePath,
				SizeBytes:     s.SizeBytes,
				SHA256:        s.SHA256,
				Verified:      s.Verified,
				VerifiedAtUTC: s.VerifiedAt,
				StartedAtUTC:  s.StartedAt,
				EndedAtUTC:    s.EndedAt,
				DurationMs:    s.DurationMs,
				ConflictError: s.ConflictError,
			})
		}

		missingSeqs := []int{}
		for _, seq := range expectedSeqs {
			if !verifiedSeqs[seq] {
				missingSeqs = append(missingSeqs, seq)
			}
		}
		sort.Ints(missingSeqs)

		newArchiveStatus := tr.ArchiveStatus
		if hasConflict {
			newArchiveStatus = "conflict"
			anyIssues = true
		} else if tr.RecordingStatus == "failed" || tr.RecordingStatus == "rejected" {
			if verifiedCount == 0 {
				newArchiveStatus = "no_media"
			}
			anyIssues = true
		} else if tr.RecordingStatus == "recording" || tr.RecordingStatus == "preparing" || tr.RecordingStatus == "stopping" || tr.RecordingStatus == "unknown" || tr.RecordingStatus == "stop_pending" {
			anyActive = true
			if newArchiveStatus == "" {
				newArchiveStatus = "pending"
			}
		} else {
			// Recording has ended (ended / early_stopped / revoked / local_stopped)
			if !tr.FinalListReceived {
				newArchiveStatus = "awaiting_final_list"
			} else if tr.ExpectedSegmentCount != nil && *tr.ExpectedSegmentCount == 0 {
				newArchiveStatus = "no_media"
				anyIssues = true
			} else if tr.ExpectedSegmentCount != nil && *tr.ExpectedSegmentCount > 0 && len(missingSeqs) == 0 && verifiedCount >= *tr.ExpectedSegmentCount {
				newArchiveStatus = "archived"
			} else {
				newArchiveStatus = "missing_segments"
			}
		}

		if newArchiveStatus != tr.ArchiveStatus {
			tr.ArchiveStatus = newArchiveStatus
			_ = m.st.UpdateTrack(tr)
		}

		// Update summary counts
		switch tr.RecordingStatus {
		case "ended", "local_stopped", "early_stopped", "revoked":
			summary.FinishedTracks++
			if tr.RecordingStatus == "early_stopped" || tr.RecordingStatus == "revoked" {
				anyIssues = true
			}
		case "failed", "rejected":
			summary.FailedTracks++
			anyIssues = true
		}
		switch tr.ArchiveStatus {
		case "archived":
			summary.ArchivedTracks++
		case "missing_segments", "awaiting_final_list", "conflict":
			summary.MissingSegmentTracks++
		case "no_media":
			summary.NoMediaTracks++
		}

		trAnoms := []protocol.ManifestAnomaly{}
		for _, an := range allAnomalies {
			if an.TrackID != nil && *an.TrackID == tr.TrackID {
				trAnoms = append(trAnoms, an)
				if an.Severity == "critical" || an.Severity == "warning" {
					anyIssues = true
				}
			}
		}

		manifestTracks = append(manifestTracks, protocol.ManifestTrack{
			TrackID:         tr.TrackID,
			DirName:         tr.DirName,
			DeviceID:        tr.DeviceID,
			DeviceName:      tr.DeviceName,
			SourceID:        tr.SourceID,
			SourceName:      tr.SourceName,
			Label:           tr.Label,
			RecordingStatus: tr.RecordingStatus,
			ArchiveStatus:   tr.ArchiveStatus,
			ErrorCode:       tr.ErrorCode,
			ErrorMessage:    tr.ErrorMessage,
			Timing: protocol.TrackTiming{
				CommandIssuedAtUTC:   tr.CommandIssuedAt,
				EngineConfirmedAtUTC: tr.EngineConfirmedAt,
				FirstFrameAtUTC:      tr.FirstFrameAt,
				FirstFrameKnown:      tr.FirstFrameKnown,
				StoppedAtUTC:         tr.StoppedAt,
				MonotonicDurationMs:  tr.MonotonicDurationMs,
			},
			ExpectedSegmentCount:    tr.ExpectedSegmentCount,
			VerifiedSegmentCount:    verifiedCount,
			MissingSegmentSequences: missingSeqs,
			Segments:                mSegs,
			Anomalies:               trAnoms,
		})
	}

	sessionAnoms := []protocol.ManifestAnomaly{}
	for _, an := range allAnomalies {
		if an.TrackID == nil {
			sessionAnoms = append(sessionAnoms, an)
			if an.Severity == "critical" || an.Severity == "warning" {
				anyIssues = true
			}
		}
	}

	// Derive overall session status
	newSessionStatus := sess.Status
	if !anyActive && sess.Status != "preparing" {
		if summary.FinishedTracks == 0 && summary.FailedTracks > 0 {
			newSessionStatus = "failed"
		} else if summary.MissingSegmentTracks > 0 {
			newSessionStatus = "archiving"
		} else if anyIssues {
			newSessionStatus = "completed_with_issues"
		} else {
			newSessionStatus = "completed"
		}
		if newSessionStatus != sess.Status {
			var endedPtr *string
			if sess.EndedAt == nil {
				now := protocol.NowUTC()
				endedPtr = &now
				sess.EndedAt = endedPtr
			}
			_ = m.st.UpdateSessionStatus(sessionID, newSessionStatus, nil, endedPtr, nil)
			sess.Status = newSessionStatus
		}
	}

	// Build clock sync summaries per device
	clockSync := make([]protocol.DeviceClockSync, 0, len(clockSamplesMap))
	devIDs := make([]string, 0, len(clockSamplesMap))
	for id := range clockSamplesMap {
		devIDs = append(devIDs, id)
	}
	sort.Strings(devIDs)
	for _, devID := range devIDs {
		samples := clockSamplesMap[devID]
		dcs := protocol.DeviceClockSync{
			DeviceID:   devID,
			DeviceName: deviceNames[devID],
			Samples:    samples,
		}
		if len(samples) > 0 {
			first := samples[0].OffsetMs
			last := samples[len(samples)-1].OffsetMs
			dcs.InitialOffsetMs = &first
			dcs.FinalOffsetMs = &last
			var rttSum float64
			for _, sm := range samples {
				rttSum += sm.RTTMs
			}
			meanRTT := rttSum / float64(len(samples))
			dcs.MeanRTTMs = &meanRTT
			if len(samples) >= 2 {
				tStart, err1 := protocol.ParseUTC(samples[0].HubSendUTC)
				tEnd, err2 := protocol.ParseUTC(samples[len(samples)-1].HubSendUTC)
				if err1 == nil && err2 == nil {
					hours := tEnd.Sub(tStart).Hours()
					if hours > 0.0001 {
						drift := (last - first) / hours
						dcs.EstimatedDriftMsPerHour = &drift
					}
				}
			}
		}
		clockSync = append(clockSync, dcs)
	}

	sm := &protocol.SessionManifest{
		SchemaVersion: protocol.SchemaVersion,
		SessionID:     sess.SessionID,
		Name:          sess.Name,
		CreatedAtUTC:  sess.CreatedAt,
		StartedAtUTC:  sess.StartedAt,
		EndedAtUTC:    sess.EndedAt,
		Status:        sess.Status,
		ArchiveTarget: tInfo,
		Summary:       summary,
		ClockSync:     clockSync,
		Tracks:        manifestTracks,
		Anomalies:     sessionAnoms,
	}
	mm := &protocol.MarkersManifest{
		SchemaVersion:       protocol.SchemaVersion,
		SessionID:           sess.SessionID,
		SessionStartedAtUTC: sess.StartedAt,
		Markers:             markerRecords,
	}
	return sm, mm, nil
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
