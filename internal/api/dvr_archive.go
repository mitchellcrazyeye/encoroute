package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
)

// GET /inputs/{id}/dvr/archive: what of an input's DVR footage is archived, as gap-free spans,
// with a signed playlist URL (append &from=&to= in unix ms, up to 12 hours per playlist).
func (s *Server) getDVRArchive(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sum, err := s.Store.DVRArchiveSummary(r.Context(), id, 5000)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := map[string]any{"archive": sum}
	if in, err := s.Store.GetInput(r.Context(), id); err == nil {
		out["storage_id"], out["keep_s"], out["window_s"] = in.DVRArchiveStorageID, in.DVRArchiveKeepS, in.DVRWindowS
		if sum.InputName == "" {
			sum.InputName = in.Name
		}
		if in.DVRArchiveStorageID != "" {
			if t, err := s.Store.GetStorageTarget(r.Context(), in.DVRArchiveStorageID); err == nil {
				out["storage_name"] = t.Name
			}
		}
	} else if sum.Chunks == 0 {
		s.fail(w, r, http.StatusNotFound, "input not found")
		return
	}
	if s.Engine != nil {
		tok, exp := s.Engine.DVRArchiveToken(id, 6*time.Hour)
		out["playlist_url"] = s.Engine.Config().PublicURL + "/hls/" + id + "/archive.m3u8?token=" + tok
		out["expires_at"] = exp.UnixMilli()
	}
	writeJSON(w, http.StatusOK, out)
}

// DELETE /inputs/{id}/dvr/archive?from=&to=: deletes the archived chunks overlapping the range
// (whole chunks of up to ten minutes) from the storage target. Without a range, all of them.
func (s *Server) deleteDVRArchive(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	q := r.URL.Query()
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	to, err := strconv.ParseInt(q.Get("to"), 10, 64)
	if err != nil || to == 0 {
		to = 1 << 62
	}
	cs, err := s.Store.DVRChunksBetween(r.Context(), id, from, to)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	deleted, freed := 0, int64(0)
	var lastErr error
	for _, c := range cs {
		if err := s.Engine.DeleteDVRChunk(r.Context(), c); err != nil {
			lastErr = err
			continue
		}
		deleted++
		freed += c.Bytes
	}
	s.audit(r, "dvr_archive.delete", "input", id, map[string]any{"from": from, "to": to, "chunks": deleted, "bytes": freed})
	if lastErr != nil && deleted == 0 {
		s.fail(w, r, http.StatusBadGateway, "could not delete from the storage target: "+lastErr.Error())
		return
	}
	out := map[string]any{"deleted": deleted, "bytes": freed}
	if lastErr != nil {
		out["error"] = lastErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}
