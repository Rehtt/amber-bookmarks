package httpapi

import (
	"net/http"
)

type tagJSON struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func (s *server) handleListTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.store.ListTags(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]tagJSON, len(tags))
	for i, t := range tags {
		items[i] = tagJSON{ID: t.ID, Name: t.Name, Count: t.Count}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *server) handleRenameTag(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "标签不存在")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	tag, merged, err := s.store.RenameTag(r.Context(), id, req.Name)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	// merged 为 true 时，返回的是被并入的已有标签，id 与请求的不同。
	writeJSON(w, http.StatusOK, struct {
		tagJSON
		Merged bool `json:"merged"`
	}{tagJSON{ID: tag.ID, Name: tag.Name, Count: tag.Count}, merged})
}

func (s *server) handleDeleteTag(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "标签不存在")
		return
	}
	if err := s.store.DeleteTag(r.Context(), id); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
