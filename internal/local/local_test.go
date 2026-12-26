package local

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

func TestLocalPathTraversalBlocked(t *testing.T) {
	dir := t.TempDir()
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = realDir
	}
	t.Setenv("MUSIC_DASHBOARD_LOCAL_DIRS", dir)
	mgr := NewManager(config.Config{MockMode: true}, platform.NewExecRunner(), config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	recEtc := httptest.NewRecorder()
	mux.ServeHTTP(recEtc, httptest.NewRequest(http.MethodGet, "/api/local/browse?path=/etc", nil))
	if recEtc.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /etc, got %d", recEtc.Code)
	}

	traversal := filepath.Join(dir, "..", "..", "etc", "passwd")
	recParent := httptest.NewRecorder()
	mux.ServeHTTP(recParent, httptest.NewRequest(http.MethodGet, "/api/local/browse?path="+traversal, nil))
	if recParent.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for traversal %s, got %d", traversal, recParent.Code)
	}
}

func TestLocalRecursiveNaturalSortAppendAndPrune(t *testing.T) {
	dir := t.TempDir()
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = realDir
	}
	t.Setenv("MUSIC_DASHBOARD_LOCAL_DIRS", dir)
	mgr := NewManager(config.Config{MockMode: true}, platform.NewExecRunner(), config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	album1 := filepath.Join(dir, "Artist", "Album1")
	album2 := filepath.Join(dir, "Artist", "Album2")
	_ = os.MkdirAll(album1, 0o755)
	_ = os.MkdirAll(album2, 0o755)
	f1 := filepath.Join(album1, "10 Track Ten.flac")
	f2 := filepath.Join(album1, "2 Track Two.flac")
	f3 := filepath.Join(album2, "03 Bonus.mp3")
	ignored := filepath.Join(album1, "cover.jpg")
	for _, p := range []string{f1, f2, f3, ignored} {
		_ = os.WriteFile(p, []byte("data"), 0o644)
	}
	ignoredDir := filepath.Join(dir, "System Volume Information")
	eaDir := filepath.Join(dir, "@eaDir")
	_ = os.MkdirAll(ignoredDir, 0o755)
	_ = os.MkdirAll(eaDir, 0o755)
	_ = os.WriteFile(filepath.Join(ignoredDir, "sys.flac"), []byte("data"), 0o644)
	_ = os.WriteFile(filepath.Join(eaDir, "meta.mp3"), []byte("data"), 0o644)

	// Browse root hides ignored dirs
	recBrowse := httptest.NewRecorder()
	mux.ServeHTTP(recBrowse, httptest.NewRequest(http.MethodGet, "/api/local/browse?path="+dir, nil))
	if recBrowse.Code != http.StatusOK {
		t.Fatalf("expected 200 browse, got %d", recBrowse.Code)
	}
	var br struct {
		Folders []FolderEntry `json:"folders"`
	}
	_ = json.NewDecoder(recBrowse.Body).Decode(&br)
	if len(br.Folders) != 1 || br.Folders[0].Name != "Artist" {
		t.Fatalf("expected only Artist folder, got %+v", br.Folders)
	}

	// Append when stopped does NOT start playback
	bodyAppend, _ := json.Marshal(map[string]any{"paths": []string{f2}, "mode": "append"})
	recApp := httptest.NewRecorder()
	mux.ServeHTTP(recApp, httptest.NewRequest(http.MethodPost, "/api/local/play", bytes.NewReader(bodyAppend)))
	if recApp.Code != http.StatusOK || strings.Contains(recApp.Body.String(), `"is_playing":true`) {
		t.Fatalf("expected append while stopped to keep is_playing=false: %s", recApp.Body.String())
	}

	// Duplicate append adds 0
	recDup := httptest.NewRecorder()
	mux.ServeHTTP(recDup, httptest.NewRequest(http.MethodPost, "/api/local/play", bytes.NewReader(bodyAppend)))
	if !strings.Contains(recDup.Body.String(), `"added_count":0`) {
		t.Fatalf("expected duplicate append added_count=0, got %s", recDup.Body.String())
	}

	// Replace with Artist folder: natural sort places "2 Track Two" before "10 Track Ten"
	bodyPlay, _ := json.Marshal(map[string]any{"paths": []string{filepath.Join(dir, "Artist")}, "mode": "replace"})
	recPlay := httptest.NewRecorder()
	mux.ServeHTTP(recPlay, httptest.NewRequest(http.MethodPost, "/api/local/play", bytes.NewReader(bodyPlay)))
	if recPlay.Code != http.StatusOK {
		t.Fatalf("expected 200 play, got %d (%s)", recPlay.Code, recPlay.Body.String())
	}

	recSt := httptest.NewRecorder()
	mux.ServeHTTP(recSt, httptest.NewRequest(http.MethodGet, "/api/local/status", nil))
	var st LocalStatus
	_ = json.NewDecoder(recSt.Body).Decode(&st)
	if !st.IsPlaying || len(st.Queue) != 3 {
		t.Fatalf("expected 3 tracks playing, got %+v", st)
	}
	if st.Queue[0].Name != "2 Track Two.flac" || st.Queue[1].Name != "10 Track Ten.flac" || st.Queue[2].Name != "03 Bonus.mp3" {
		t.Fatalf("unexpected natural sort order: %+v", st.Queue)
	}

	// Delete Album1 -> status auto-prunes disappeared tracks and stops playback
	_ = os.RemoveAll(album1)
	recPruned := httptest.NewRecorder()
	mux.ServeHTTP(recPruned, httptest.NewRequest(http.MethodGet, "/api/local/status", nil))
	var stPruned LocalStatus
	_ = json.NewDecoder(recPruned.Body).Decode(&stPruned)
	if stPruned.IsPlaying || len(stPruned.Queue) != 1 || stPruned.Queue[0].Name != "03 Bonus.mp3" {
		t.Fatalf("expected pruned queue with 1 track and stopped, got %+v", stPruned)
	}
}

func TestLocalSharedModeMountGuardAndLsblk(t *testing.T) {
	mgr := NewManager(config.Config{
		MockMode:     true,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, platform.NewExecRunner(), config.SetupLogger("ERROR", &bytes.Buffer{}))
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	for _, path := range []string{"/api/local/mount", "/api/local/unmount"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"dev":"sda1"}`)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 in shared mode for %s, got %d", path, rec.Code)
		}
	}

	var parsed struct {
		Blockdevices []lsblkNode `json:"blockdevices"`
	}
	sample := `{"blockdevices":[{"name":"sda","type":"disk","tran":"usb","rm":true,"children":[{"name":"sda1","type":"part","fstype":"exfat","label":"MYUSB","size":"64G","mountpoint":"/media/musicbox/MYUSB"}]}]}`
	if err := json.Unmarshal([]byte(sample), &parsed); err != nil {
		t.Fatal(err)
	}
	devs := walkLsblkUSB(parsed.Blockdevices, false)
	if len(devs) != 1 || devs[0].Dev != "sda1" || !devs[0].Mounted {
		t.Fatalf("unexpected lsblk parsed devices: %+v", devs)
	}
}
