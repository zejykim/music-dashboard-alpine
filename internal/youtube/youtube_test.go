package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeYTRunner struct {
	mu             sync.Mutex
	calls          [][]string
	failFirst      bool
	failVersion    bool
	searchStdout   string
	timeoutSearch  bool
	timeoutExtract bool
	versionCalls   int
	upgradeCalls   int
	extractCalls   int
	holdExtract    chan struct{}
}

func (f *fakeYTRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.mu.Unlock()

	joined := strings.Join(args, " ")
	if strings.Contains(joined, "--version") {
		f.mu.Lock()
		f.versionCalls++
		failVer := f.failVersion
		f.mu.Unlock()
		if failVer {
			return platform.CmdResult{Code: 1, Stderr: "timeout"}
		}
		return platform.CmdResult{Code: 0, Stdout: "2026.10.15\n"}
	}
	if strings.Contains(joined, " -U") {
		f.mu.Lock()
		f.upgradeCalls++
		f.mu.Unlock()
		return platform.CmdResult{Code: 0, Stdout: "Updated yt-dlp"}
	}
	if strings.Contains(joined, "--print") {
		f.mu.Lock()
		timeoutSearch := f.timeoutSearch
		searchOut := f.searchStdout
		f.mu.Unlock()
		if timeoutSearch {
			return platform.CmdResult{Code: -1, Stderr: "명령어 실행 시간 초과 (Timeout)"}
		}
		if searchOut != "" {
			return platform.CmdResult{Code: 0, Stdout: searchOut}
		}
		return platform.CmdResult{
			Code:   0,
			Stdout: "dQw4w9WgXcQ\tTest Song\tTest Channel\t03:32\t212\n",
		}
	}
	if strings.Contains(joined, "--dump-single-json") {
		if f.holdExtract != nil {
			<-f.holdExtract
		}
		f.mu.Lock()
		f.extractCalls++
		n := f.extractCalls
		timeoutExtract := f.timeoutExtract
		fail := f.failFirst && n == 1
		f.mu.Unlock()
		if timeoutExtract {
			return platform.CmdResult{Code: -1, Stderr: "명령어 실행 시간 초과 (Timeout)"}
		}
		if fail {
			return platform.CmdResult{Code: 1, Stderr: "HTTP Error 403"}
		}
		return platform.CmdResult{
			Code:   0,
			Stdout: `{"id":"dQw4w9WgXcQ","title":"Retry Success Song","uploader":"Channel","duration":212,"url":"https://audio.example/stream"}`,
		}
	}
	return platform.CmdResult{Code: 0}
}

func (f *fakeYTRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeYTRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func TestYouTubeSearchPlayRetryAndHistory(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{DataDir: dir, MockMode: true}
	runner := &fakeYTRunner{failFirst: true}
	mgr := NewManager(cfg, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// Search
	recSearch := httptest.NewRecorder()
	mux.ServeHTTP(recSearch, httptest.NewRequest(http.MethodPost, "/api/youtube/search", strings.NewReader(`{"query":"lofi","limit":5}`)))
	if recSearch.Code != http.StatusOK {
		t.Fatalf("expected 200 search, got %d", recSearch.Code)
	}
	var searchRes []YouTubeSearchResult
	_ = json.NewDecoder(recSearch.Body).Decode(&searchRes)
	if len(searchRes) != 1 || searchRes[0].ID != "dQw4w9WgXcQ" {
		t.Fatalf("unexpected search results: %+v", searchRes)
	}

	// Play with automatic yt-dlp -U retry
	recPlay := httptest.NewRecorder()
	mux.ServeHTTP(recPlay, httptest.NewRequest(http.MethodPost, "/api/youtube/play", strings.NewReader(`{"query":"dQw4w9WgXcQ"}`)))
	if recPlay.Code != http.StatusOK {
		t.Fatalf("expected 200 play after retry, got %d (%s)", recPlay.Code, recPlay.Body.String())
	}

	// Status & History
	recHist := httptest.NewRecorder()
	mux.ServeHTTP(recHist, httptest.NewRequest(http.MethodGet, "/api/youtube/history", nil))
	var hist HistoryData
	_ = json.NewDecoder(recHist.Body).Decode(&hist)
	if len(hist.Recent) != 1 || hist.Recent[0].Title != "Retry Success Song" {
		t.Fatalf("expected 1 recent track, got %+v", hist.Recent)
	}

	// Favorite toggle on -> off
	favPayload := `{"track":{"id":"dQw4w9WgXcQ","title":"Retry Success Song","uploader":"Channel","thumbnail":"","duration":212,"duration_string":"03:32","url":"https://www.youtube.com/watch?v=dQw4w9WgXcQ"}}`
	recFav1 := httptest.NewRecorder()
	mux.ServeHTTP(recFav1, httptest.NewRequest(http.MethodPost, "/api/youtube/favorites", strings.NewReader(favPayload)))
	if recFav1.Code != http.StatusOK || !strings.Contains(recFav1.Body.String(), `"is_favorite":true`) {
		t.Fatalf("expected favorite true, got %s", recFav1.Body.String())
	}

	// Clear recent history
	recDel := httptest.NewRecorder()
	mux.ServeHTTP(recDel, httptest.NewRequest(http.MethodDelete, "/api/youtube/history", nil))
	if recDel.Code != http.StatusOK || len(mgr.GetHistory().Recent) != 0 {
		t.Fatalf("expected recent history cleared")
	}

	// Cap at 30 recent tracks
	for i := 0; i < 35; i++ {
		mgr.addRecentTrack(YouTubeTrack{ID: fmt.Sprintf("vid-%02d", i), Title: fmt.Sprintf("Track %d", i)})
	}
	if got := len(mgr.GetHistory().Recent); got != 30 {
		t.Fatalf("expected recent capped at 30, got %d", got)
	}
}

func TestYouTubePlayConcurrentTryLock429(t *testing.T) {
	dir := t.TempDir()
	hold := make(chan struct{})
	mgr := NewManager(config.Config{DataDir: dir, MockMode: true}, &fakeYTRunner{holdExtract: hold}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	done1 := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/youtube/play", strings.NewReader(`{"query":"dQw4w9WgXcQ"}`)))
		done1 <- rec.Code
	}()

	time.Sleep(30 * time.Millisecond)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/youtube/play", strings.NewReader(`{"query":"dQw4w9WgXcQ"}`)))
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on concurrent play, got %d", rec2.Code)
	}
	close(hold)
	if c := <-done1; c != http.StatusOK {
		t.Fatalf("expected first play 200, got %d", c)
	}
}

func TestGetEngineVersionFailureCooldownAndSingleFlight(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeYTRunner{failVersion: true}
	mgr := NewManager(config.Config{DataDir: dir}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))

	if got := mgr.getEngineVersion(context.Background()); got != "알 수 없음" {
		t.Fatalf("expected unknown on failure, got %q", got)
	}
	if got := mgr.getEngineVersion(context.Background()); got != "알 수 없음" {
		t.Fatalf("expected unknown during cooldown, got %q", got)
	}
	if runner.versionCalls != 1 {
		t.Fatalf("expected failure cooldown to suppress second probe, got %d calls", runner.versionCalls)
	}

	// Concurrent probes on cold cache serialize through verMu and only run once
	runner2 := &fakeYTRunner{}
	mgr2 := NewManager(config.Config{DataDir: dir}, runner2, config.SetupLogger("ERROR", &bytes.Buffer{}))
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = mgr2.getEngineVersion(context.Background())
		}()
	}
	wg.Wait()
	if runner2.versionCalls != 1 {
		t.Fatalf("expected single-flight version check (1 call), got %d", runner2.versionCalls)
	}
}

func TestYouTubeSearchFiltersChannelIDsAndRespectsLimit(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeYTRunner{
		searchStdout: strings.Join([]string{
			"UC3SyT4_WLHzN7JmHQwKQZww\tOfficial Channel\tIU\tNA\tNA",
			"6aXfyTDQIno\tValid Song 1\tIU\t03:10\t190",
			"PL1234567890abcdef\tSome Playlist\tIU\tNA\tNA",
			"ZS_GsTbibTU\tValid Song 2\tIU\t04:05\t245",
			"dQw4w9WgXcQ\tValid Song 3\tOther\t03:32\t212",
		}, "\n"),
	}
	mgr := NewManager(config.Config{DataDir: dir, MockMode: true}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/youtube/search", strings.NewReader(`{"query":"IU","limit":2}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var results []YouTubeSearchResult
	if err := json.NewDecoder(rec.Body).Decode(&results); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d: %+v", len(results), results)
	}
	if results[0].ID != "6aXfyTDQIno" || results[1].ID != "ZS_GsTbibTU" {
		t.Fatalf("unexpected filtered results: %+v", results)
	}
}

func TestYouTubeSearchTimeoutReturns504(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeYTRunner{timeoutSearch: true}
	mgr := NewManager(config.Config{DataDir: dir, MockMode: true}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/youtube/search", strings.NewReader(`{"query":"IU","limit":6}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on search timeout, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "유튜브 검색 시간이 초과되었습니다") {
		t.Fatalf("expected timeout detail, got %s", rec.Body.String())
	}
}

func TestYouTubePlayTimeoutReturns504WithoutUpgrade(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeYTRunner{timeoutExtract: true}
	mgr := NewManager(config.Config{DataDir: dir, MockMode: true}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/youtube/play", strings.NewReader(`{"query":"6aXfyTDQIno"}`)))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on extract timeout, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "유튜브 오디오 스트림 추출 시간이 초과되었습니다") {
		t.Fatalf("expected extract timeout detail, got %s", rec.Body.String())
	}
	if runner.upgradeCalls != 0 {
		t.Fatalf("expected no yt-dlp -U upgrade on timeout, got %d", runner.upgradeCalls)
	}
}
