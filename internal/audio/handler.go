package audio

import (
	"net/http"

	"music-dashboard/internal/platform"
)

// RegisterRoutes mounts all 11 /api/audio endpoints onto mux.
func (e *Engine) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/audio/status", e.handleStatus)
	mux.HandleFunc("POST /api/audio/volume", e.handleVolume)
	mux.HandleFunc("POST /api/audio/mute", e.handleMute)
	mux.HandleFunc("POST /api/audio/mono", e.handleMono)
	mux.HandleFunc("POST /api/audio/auto-switch", e.handleAutoSwitch)
	mux.HandleFunc("POST /api/audio/sink/default", e.handleDefaultSink)
	mux.HandleFunc("GET /api/audio/patchbay", e.handlePatchbay)
	mux.HandleFunc("GET /api/audio/sources", e.handleSources)
	mux.HandleFunc("POST /api/audio/sources/{source_id}/volume", e.handleSourceVolume)
	mux.HandleFunc("POST /api/audio/sources/{source_id}/mute", e.handleSourceMute)
	mux.HandleFunc("POST /api/audio/transport", e.handleTransport)
}

func (e *Engine) handleStatus(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, e.GetAudioStatus(r.Context()))
}

func (e *Engine) handleVolume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Volume int `json:"volume"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	vol, err := e.SetVolume(r.Context(), req.Volume)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "volume": vol})
}

func (e *Engine) handleMute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Muted *bool `json:"muted"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if err := e.ToggleMute(r.Context(), req.Muted); err != nil {
		platform.WriteError(w, err)
		return
	}
	if e.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "muted": req.Muted})
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (e *Engine) handleMono(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := e.SetMonoMode(r.Context(), req.Enabled)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (e *Engine) handleAutoSwitch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	target, err := e.SetAutoSwitchMode(req.Enabled)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	msg := "기본 믹싱 모드로 전환되었습니다. (모든 입력 동시 출력)"
	if target {
		msg = "새 입력 재생 시 2초 크로스페이드 자동 전환이 활성화되었습니다."
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":              "ok",
		"auto_switch_enabled": target,
		"message":             msg,
	})
}

func (e *Engine) handleDefaultSink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int `json:"id"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := e.SetDefaultSink(r.Context(), req.ID)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (e *Engine) handlePatchbay(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, e.GetPatchbay(r.Context()))
}

func (e *Engine) handleSources(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, e.GetSourceVolumesInfo(r.Context(), nil, nil))
}

func (e *Engine) handleSourceVolume(w http.ResponseWriter, r *http.Request) {
	sourceID := r.PathValue("source_id")
	var req struct {
		Volume int `json:"volume"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, e.SetSourceVolume(r.Context(), sourceID, req.Volume))
}

func (e *Engine) handleSourceMute(w http.ResponseWriter, r *http.Request) {
	sourceID := r.PathValue("source_id")
	var req struct {
		Muted *bool `json:"muted"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, e.SetSourceMute(r.Context(), sourceID, req.Muted))
}

func (e *Engine) handleTransport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := e.ControlTransport(r.Context(), req.Action)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}
