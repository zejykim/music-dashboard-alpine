package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
)

// WriteFileAtomic writes data to a unique temporary file, sets perm, and atomically replaces path.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmpPath := fmt.Sprintf("%s.%d.%s.tmp", path, os.Getpid(), uuid.NewString())
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// WriteJSONAtomic encodes v as indented JSON and writes it atomically with perm.
func WriteJSONAtomic(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WriteFileAtomic(path, data, perm)
}

// JSONCache caches a JSON-decoded file value keyed by file modification time and size.
type JSONCache[T any] struct {
	path    string
	mu      sync.Mutex
	hasVal  bool
	modTime time.Time
	size    int64
	cached  T
}

// NewJSONCache constructs a JSONCache for the target file path.
func NewJSONCache[T any](path string) *JSONCache[T] {
	return &JSONCache[T]{path: path}
}

// Path returns the watched file path.
func (c *JSONCache[T]) Path() string {
	return c.path
}

// Invalidate clears the in-memory cached entry.
func (c *JSONCache[T]) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	var zero T
	c.cached = zero
	c.hasVal = false
	c.modTime = time.Time{}
	c.size = 0
}

// Load returns the decoded JSON value, reloading only when file mtime or size changed.
// When the file does not exist, it returns (zero, false, nil).
func (c *JSONCache[T]) Load() (T, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var zero T
	info, err := os.Stat(c.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.hasVal = false
			c.cached = zero
			return zero, false, nil
		}
		return zero, false, err
	}

	if c.hasVal && info.ModTime().Equal(c.modTime) && info.Size() == c.size {
		return c.cached, true, nil
	}

	raw, err := os.ReadFile(c.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.hasVal = false
			c.cached = zero
			return zero, false, nil
		}
		return zero, false, err
	}

	var decoded T
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return zero, false, err
	}

	c.cached = decoded
	c.modTime = info.ModTime()
	c.size = info.Size()
	c.hasVal = true
	return decoded, true, nil
}
