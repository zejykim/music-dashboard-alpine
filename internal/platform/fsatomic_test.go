package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteFileAtomicAndNoTempLeftover(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "cfg.json")

	if err := WriteJSONAtomic(target, map[string]int{"port": 8100}, 0o600); err != nil {
		t.Fatalf("first write failed: %v", err)
	}
	if err := WriteJSONAtomic(target, map[string]int{"port": 8200}, 0o600); err != nil {
		t.Fatalf("overwrite failed: %v", err)
	}

	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "8200") {
		t.Fatalf("expected updated content, got %s", string(raw))
	}

	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "cfg.json" {
		t.Fatalf("expected only cfg.json with no leftover tmp files, got %#v", entries)
	}
}

func TestJSONCacheLifecycle(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "data.json")
	cache := NewJSONCache[map[string]string](target)

	if _, exists, err := cache.Load(); err != nil || exists {
		t.Fatalf("expected missing file (exists=false, err=nil), got exists=%v err=%v", exists, err)
	}

	if err := WriteJSONAtomic(target, map[string]string{"v": "one"}, 0o600); err != nil {
		t.Fatal(err)
	}
	val1, exists, err := cache.Load()
	if err != nil || !exists || val1["v"] != "one" {
		t.Fatalf("unexpected first load: val=%v exists=%v err=%v", val1, exists, err)
	}

	// Ensure mtime advances before rewriting
	time.Sleep(15 * time.Millisecond)
	if err := WriteJSONAtomic(target, map[string]string{"v": "two-longer"}, 0o600); err != nil {
		t.Fatal(err)
	}
	val2, exists, err := cache.Load()
	if err != nil || !exists || val2["v"] != "two-longer" {
		t.Fatalf("expected cache reload after update, got val=%v exists=%v err=%v", val2, exists, err)
	}

	cache.Invalidate()
	val3, exists, err := cache.Load()
	if err != nil || !exists || val3["v"] != "two-longer" {
		t.Fatalf("expected load after Invalidate, got val=%v exists=%v err=%v", val3, exists, err)
	}
}
