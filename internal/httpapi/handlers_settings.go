package httpapi

import (
	"net/http"

	"bookmark/internal/store"
)

type settingsJSON struct {
	SnapshotIntervalMinutes int64 `json:"snapshot_interval_minutes"` // 0 表示关闭自动更新
	MinIntervalMinutes      int64 `json:"min_interval_minutes"`
	MaxIntervalMinutes      int64 `json:"max_interval_minutes"`
	// InvalidStoredValue 为 true 表示库里保存的间隔已损坏，上面返回的是默认值，保存一次即可覆盖。
	// 在此之前调度器暂停自动更新。
	InvalidStoredValue bool `json:"invalid_stored_value,omitempty"`
}

func (s *server) settings(r *http.Request) (settingsJSON, error) {
	v, invalid, err := s.store.SnapshotIntervalSetting(r.Context())
	return settingsJSON{
		SnapshotIntervalMinutes: v,
		MinIntervalMinutes:      s.minIntervalMinutes,
		MaxIntervalMinutes:      maxIntervalMinutes,
		InvalidStoredValue:      invalid,
	}, err
}

func (s *server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.settings(r)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePutSettings 更新运行时设置。全局间隔不能是 null（没有可继承的上一级），只能是 0 或范围内的分钟数。
func (s *server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SnapshotIntervalMinutes *int64 `json:"snapshot_interval_minutes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.SnapshotIntervalMinutes == nil {
		s.writeStoreError(w, r, &store.ValidationError{Msg: "缺少 snapshot_interval_minutes"})
		return
	}
	if err := s.validateInterval(req.SnapshotIntervalMinutes); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if err := s.store.SetSnapshotIntervalMinutes(r.Context(), *req.SnapshotIntervalMinutes); err != nil {
		s.internalError(w, r, err)
		return
	}
	out, err := s.settings(r)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
