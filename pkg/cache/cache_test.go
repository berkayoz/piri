package cache

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestPutGetVerify(t *testing.T) {
	c := &Cache{Dir: t.TempDir()}
	d, err := c.Put([]byte("hello"), "")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Has(d) {
		t.Fatal("Has = false after Put")
	}
	got, err := c.Get(d)
	if err != nil || string(got) != "hello" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if _, err := c.Put([]byte("other"), d); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("Put with wrong digest: %v", err)
	}
	// Corrupt the blob: Get must notice and remove it.
	h, _ := ParseDigest(d)
	os.WriteFile(c.path(h), []byte("HELLO"), 0o644)
	if _, err := c.Get(d); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("Get of corrupt blob: %v", err)
	}
	if _, err := c.Get(d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("corrupt blob not removed: %v", err)
	}
}

func TestParseDigest(t *testing.T) {
	for _, bad := range []string{"", "sha256:abc", "md5:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("A", 64), "sha256:" + strings.Repeat("g", 64), "sha256:../../" + strings.Repeat("a", 58)} {
		if _, err := ParseDigest(bad); err == nil {
			t.Errorf("ParseDigest(%q) accepted", bad)
		}
	}
}
