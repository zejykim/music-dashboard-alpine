package radio

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

func TestRadioChannelsAndMockLifecycle(t *testing.T) {
	cfg := config.Config{MockMode: true}
	mgr := NewManager(cfg, platform.NewExecRunner(), config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// 15 channels
	recCh := httptest.NewRecorder()
	mux.ServeHTTP(recCh, httptest.NewRequest(http.MethodGet, "/api/radio/channels", nil))
	if recCh.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recCh.Code)
	}
	var chs []RadioChannel
	if err := json.NewDecoder(recCh.Body).Decode(&chs); err != nil {
		t.Fatal(err)
	}
	if len(chs) != 15 {
		t.Fatalf("expected 15 radio channels, got %d", len(chs))
	}
	for _, ch := range chs {
		if ch.ID == "gugak_fm" {
			t.Fatalf("expected gugak_fm to be removed")
		}
		if ch.Frequency != nil {
			t.Fatalf("expected nil frequency for channel %s, got %q", ch.ID, *ch.Frequency)
		}
	}

	// Removed gugak_fm channel -> 404
	recGugak := httptest.NewRecorder()
	mux.ServeHTTP(recGugak, httptest.NewRequest(http.MethodPost, "/api/radio/play", strings.NewReader(`{"channel_id":"gugak_fm"}`)))
	if recGugak.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for removed gugak_fm, got %d", recGugak.Code)
	}

	// Unknown channel -> 404
	rec404 := httptest.NewRecorder()
	mux.ServeHTTP(rec404, httptest.NewRequest(http.MethodPost, "/api/radio/play", strings.NewReader(`{"channel_id":"unknown"}`)))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec404.Code)
	}

	// Play CBS Music FM (static HLS)
	recPlay := httptest.NewRecorder()
	mux.ServeHTTP(recPlay, httptest.NewRequest(http.MethodPost, "/api/radio/play", strings.NewReader(`{"channel_id":"cbs_music"}`)))
	if recPlay.Code != http.StatusOK {
		t.Fatalf("expected 200 play, got %d (%s)", recPlay.Code, recPlay.Body.String())
	}

	// Pause -> Volume -> Status -> Stop
	recPause := httptest.NewRecorder()
	mux.ServeHTTP(recPause, httptest.NewRequest(http.MethodPost, "/api/radio/pause", nil))
	if recPause.Code != http.StatusOK {
		t.Fatalf("expected 200 pause, got %d", recPause.Code)
	}

	recVol := httptest.NewRecorder()
	mux.ServeHTTP(recVol, httptest.NewRequest(http.MethodPost, "/api/radio/volume", strings.NewReader(`{"volume":140}`)))
	if recVol.Code != http.StatusOK || mgr.Volume() != 100 {
		t.Fatalf("expected clamped volume 100, got code=%d vol=%d", recVol.Code, mgr.Volume())
	}

	recSt := httptest.NewRecorder()
	mux.ServeHTTP(recSt, httptest.NewRequest(http.MethodGet, "/api/radio/status", nil))
	var st RadioStatus
	_ = json.NewDecoder(recSt.Body).Decode(&st)
	if !st.IsPlaying || !st.IsPaused || st.CurrentChannelID == nil || *st.CurrentChannelID != "cbs_music" {
		t.Fatalf("unexpected status: %+v", st)
	}

	recStop := httptest.NewRecorder()
	mux.ServeHTTP(recStop, httptest.NewRequest(http.MethodPost, "/api/radio/stop", nil))
	if recStop.Code != http.StatusOK || mgr.IsPlaying() {
		t.Fatalf("expected stopped after /stop, playing=%v", mgr.IsPlaying())
	}
}

func TestResolveDynamicStreamsKBS_MBC_SBS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/landing/live/channel_code/24"):
			_, _ = fmt.Fprint(w, `{"channel_item":[{"media_type":"radio","service_url":"https://kbs.example/1fm.m3u8"}]}`)
		case r.URL.Path == "/aacplay.ashx":
			_, _ = fmt.Fprint(w, "https://mbc.example/mfm.m3u8")
		case strings.HasPrefix(r.URL.Path, "/play-api/1.0/livestream/"):
			_, _ = fmt.Fprint(w, "https://sbs.example/power.m3u8")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mgr := NewManager(config.Config{MockMode: true}, platform.NewExecRunner(), config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.kbsBaseURL = srv.URL
	mgr.mbcBaseURL = srv.URL
	mgr.sbsBaseURL = srv.URL

	ctx := context.Background()
	if got := mgr.ResolveStreamURL(ctx, "kbs_1fm"); got != "https://kbs.example/1fm.m3u8" {
		t.Fatalf("KBS resolve mismatch: %q", got)
	}
	if got := mgr.ResolveStreamURL(ctx, "mbc_fm4u"); got != "https://mbc.example/mfm.m3u8" {
		t.Fatalf("MBC resolve mismatch: %q", got)
	}
	if got := mgr.ResolveStreamURL(ctx, "sbs_powerfm"); got != "https://sbs.example/power.m3u8" {
		t.Fatalf("SBS resolve mismatch: %q", got)
	}
}
