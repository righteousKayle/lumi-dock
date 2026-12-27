package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Accept only an opaque segment identity. Neither the path nor the media type
// comes from the browser. OpenRoot confines all symlink resolution to the project.
func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	sid, tid, id := r.PathValue("sessionId"), r.PathValue("trackId"), r.PathValue("segmentId")
	seg, err := s.Coord.Store.GetSegment(sid, tid, id)
	if err != nil || seg == nil || !seg.Verified || seg.ConflictError != nil || seg.RelativePath == nil {
		http.NotFound(w, r)
		return
	}
	sess, err := s.Coord.Store.GetSession(sid)
	if err != nil || sess == nil {
		http.NotFound(w, r)
		return
	}
	target, err := s.Coord.Store.GetArchiveTarget(sess.TargetID)
	if err != nil || target == nil {
		http.NotFound(w, r)
		return
	}
	if ok, _ := s.Coord.Archive.CheckTarget(target); !ok {
		writeError(w, 503, "offline", "归档目标离线")
		return
	}
	root, err := os.OpenRoot(s.Coord.Archive.SessionProjectDir(target, sess))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	path := filepath.FromSlash(*seg.RelativePath)
	mime := map[string]string{".mp4": "video/mp4", ".webm": "video/webm", ".mkv": "video/x-matroska", ".mov": "video/quicktime"}[strings.ToLower(filepath.Ext(path))]
	if mime == "" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	file, err := root.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != seg.SizeBytes {
		writeError(w, 409, "changed", "归档文件已变更")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, st.Name(), st.ModTime(), file)
}
