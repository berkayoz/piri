// Package cache is piri's content-addressed blob cache (docs/02
// "Resolver"): blobs live at <dir>/blobs/sha256/<hex>, are written
// atomically, and are verified against their digest on every read
// (docs/11 "Digests everywhere").
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Cache is a blob cache rooted at a directory.
type Cache struct{ Dir string }

// DefaultDir is $XDG_CACHE_HOME/piri, or the OS user cache directory.
func DefaultDir() (string, error) {
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		return filepath.Join(d, "piri"), nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("no cache directory (set --cache-dir or XDG_CACHE_HOME): %v", err)
	}
	return filepath.Join(d, "piri"), nil
}

// New returns a cache in dir ("" for DefaultDir).
func New(dir string) (*Cache, error) {
	if dir == "" {
		var err error
		if dir, err = DefaultDir(); err != nil {
			return nil, err
		}
	}
	return &Cache{Dir: dir}, nil
}

// ErrNotFound is returned by Get for blobs that aren't cached.
var ErrNotFound = errors.New("not in cache")

// ParseDigest checks a "sha256:<64 hex>" digest and returns the hex part.
func ParseDigest(d string) (string, error) {
	h, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(h) != 64 || strings.ToLower(h) != h {
		return "", fmt.Errorf("invalid digest %q (want sha256:<64 lowercase hex digits>)", d)
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", fmt.Errorf("invalid digest %q", d)
	}
	return h, nil
}

// Digest returns "sha256:<hex>" of data.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (c *Cache) path(h string) string { return filepath.Join(c.Dir, "blobs", "sha256", h) }

// Get returns a cached blob after checking its content against the digest.
// A blob whose content doesn't match is deleted and reported as an error.
func (c *Cache) Get(digest string) ([]byte, error) {
	h, err := ParseDigest(digest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(c.path(h))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if got := Digest(data); got != digest {
		os.Remove(c.path(h))
		return nil, fmt.Errorf("cached blob %s is corrupt (content hashes to %s); it was removed, retry to fetch it again", digest, got)
	}
	return data, nil
}

// Put stores data under its digest and returns the digest. If want is not
// empty, data must hash to it.
func (c *Cache) Put(data []byte, want string) (string, error) {
	d := Digest(data)
	if want != "" && d != want {
		return "", fmt.Errorf("digest mismatch: expected %s, content hashes to %s", want, d)
	}
	h, _ := ParseDigest(d)
	p := c.path(h)
	if st, err := os.Stat(p); err == nil && st.Size() == int64(len(data)) {
		return d, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-"+h[:12]+"-*")
	if err != nil {
		return "", err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return "", errors.Join(werr, cerr)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return d, nil
}

// Has reports whether a blob is cached (without verifying it).
func (c *Cache) Has(digest string) bool {
	h, err := ParseDigest(digest)
	if err != nil {
		return false
	}
	_, err = os.Stat(c.path(h))
	return err == nil
}
