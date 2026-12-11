package meta

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/rasalas/hoist/internal/private"
)

// HashCache remembers the SHA-256 of local files in the project's
// .hoist/cache/, keyed by path, size and modification time, so unchanged
// files are not hashed again. It is only an accelerator: a damaged or
// missing cache means hashing again.
type HashCache struct {
	file    string
	entries map[string]hashEntry
	dirty   bool
	now     func() time.Time
}

type hashEntry struct {
	Size    int64  `json:"size"`
	MtimeNs int64  `json:"mtime_ns"`
	SHA256  string `json:"sha256"`
}

// hashCacheFile is the cache inside the cache folder.
const hashCacheFile = "hashes.json"

// racyWindow skips caching files modified this recently: a write within
// the same clock tick would keep size and time but change the content.
const racyWindow = 2 * time.Second

// OpenHashCache loads the cache in dir (the project's .hoist/cache).
func OpenHashCache(dir string) *HashCache {
	c := &HashCache{file: filepath.Join(dir, hashCacheFile), entries: map[string]hashEntry{}, now: time.Now}
	if b, err := os.ReadFile(c.file); err == nil {
		var m map[string]hashEntry
		if json.Unmarshal(b, &m) == nil && m != nil {
			c.entries = m
		}
	}
	return c
}

// Sum returns the size and SHA-256 of the file at abs; key names it in the cache.
func (c *HashCache) Sum(key, abs string) (int64, [32]byte, error) {
	var sum [32]byte
	fi, err := os.Stat(abs)
	if err != nil {
		return 0, sum, err
	}
	if !fi.Mode().IsRegular() {
		return 0, sum, &fs.PathError{Op: "hash", Path: abs, Err: errors.New("not a regular file")}
	}
	mt := fi.ModTime().UnixNano()
	if e, ok := c.entries[key]; ok && e.Size == fi.Size() && e.MtimeNs == mt {
		if b, err := hex.DecodeString(e.SHA256); err == nil && len(b) == len(sum) {
			copy(sum[:], b)
			return e.Size, sum, nil
		}
	}
	f, err := os.Open(abs)
	if err != nil {
		return 0, sum, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, sum, err
	}
	copy(sum[:], h.Sum(nil))
	if n == fi.Size() && c.now().Sub(fi.ModTime()) > racyWindow {
		c.entries[key] = hashEntry{Size: n, MtimeNs: mt, SHA256: hex.EncodeToString(sum[:])}
		c.dirty = true
	}
	return n, sum, nil
}

// Save writes the cache if it changed. The folder is owner-only and ignores itself in git.
func (c *HashCache) Save() error {
	if !c.dirty {
		return nil
	}
	dir := filepath.Dir(c.file)
	if err := private.Root(dir); err != nil {
		return err
	}
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignore); errors.Is(err, fs.ErrNotExist) {
		_ = private.WriteFile(ignore, []byte("*\n"))
	}
	b, err := json.Marshal(c.entries)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hashes-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), c.file); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	c.dirty = false
	return nil
}
