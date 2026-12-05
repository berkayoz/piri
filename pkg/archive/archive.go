// Package archive builds and reads package archives (.piri.tgz), the
// content layer of a published package (docs/03 "Reproducible packaging").
//
// Build is a pure function of the package sources: entries are sorted by
// path, every mtime is 0 (or SOURCE_DATE_EPOCH), uid/gid are 0 with no
// owner names, modes are 0644 or 0755, and the gzip header carries no
// timestamp or name. The package digest is the archive's sha256.
package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"piri.dev/piri/pkg/pkgsrc"
)

// Extension is the file extension of package archives.
const Extension = ".piri.tgz"

// Limits on archives read from disk or a registry. Packages are source
// code and small files, so these are generous.
const (
	MaxArchiveSize = 64 << 20  // compressed
	MaxTotalSize   = 256 << 20 // uncompressed
	MaxEntries     = 10_000
	MaxEntrySize   = 64 << 20
)

// FileName is the archive name for a package: "<name>-<version>.piri.tgz".
func FileName(name, version string) string { return name + "-" + version + Extension }

// Options control Build.
type Options struct {
	// Epoch is the mtime of every entry. Zero means SOURCE_DATE_EPOCH if
	// set, else the Unix epoch.
	Epoch *time.Time
}

// Archive is a built package archive.
type Archive struct {
	Data   []byte
	Digest string   // "sha256:<hex>" of Data
	Files  []string // package-relative paths, sorted
}

// ProjectFile is the starlark-project.json that earlier versions of piri
// wrote for editors; it describes the files on one machine, so it isn't
// packaged.
const ProjectFile = "starlark-project.json"

// Files lists the files Build puts into the archive: every package file
// except tests/, dot-directories (.git/ and .piri/), the .piriignore file
// itself, starlark-project.json,
// package archives at the top level (piri package's output) and everything
// .piriignore excludes. Dependencies are never included; they're
// referenced by digest in piri.lock.
func Files(pkg *pkgsrc.Package) ([]string, error) {
	var ig *Ignore
	if pkg.Exists(IgnoreFile) {
		data, err := pkg.ReadFile(IgnoreFile)
		if err != nil {
			return nil, err
		}
		if ig, err = ParseIgnore(string(data)); err != nil {
			return nil, err
		}
	}
	all, err := pkg.Walk()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range all {
		switch {
		case strings.HasPrefix(f, "tests/"), f == IgnoreFile, f == ProjectFile:
			continue
		case !strings.Contains(f, "/") && strings.HasSuffix(f, Extension):
			continue
		case ig.Ignored(f):
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

// Build creates the reproducible archive of a package.
func Build(pkg *pkgsrc.Package, opts Options) (*Archive, error) {
	epoch, err := epochTime(opts.Epoch)
	if err != nil {
		return nil, err
	}
	files, err := Files(pkg)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, f := range files {
		st, err := pkg.Stat(f)
		if err != nil {
			return nil, err
		}
		mode := int64(0o644)
		if st.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     f,
			Mode:     mode,
			Size:     st.Size(),
			ModTime:  epoch,
			Format:   tar.FormatPAX,
		}
		// PAX records only what USTAR can't hold (long names), and no
		// access/change times, so the header is stable.
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		n, err := pkg.Copy(f, tw)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", f, err)
		}
		if n != st.Size() {
			return nil, fmt.Errorf("%s changed while packaging", f)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return &Archive{Data: buf.Bytes(), Digest: Digest(buf.Bytes()), Files: files}, nil
}

func epochTime(t *time.Time) (time.Time, error) {
	if t != nil {
		return t.UTC(), nil
	}
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return time.Time{}, fmt.Errorf("SOURCE_DATE_EPOCH=%q is not a Unix timestamp", s)
		}
		return time.Unix(n, 0).UTC(), nil
	}
	return time.Unix(0, 0).UTC(), nil
}

// Digest returns "sha256:<hex>" of data.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Extract reads an archive into an in-memory file tree. Only regular files
// (and directory entries, which are ignored) are allowed; paths must stay
// inside the package; sizes and entry counts are bounded.
func Extract(data []byte) (*MemFS, error) {
	if len(data) > MaxArchiveSize {
		return nil, fmt.Errorf("package archive is %d bytes, more than the limit of %d MiB", len(data), MaxArchiveSize>>20)
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("package archive: %v", err)
	}
	tr := tar.NewReader(zr)
	fsys := newMemFS()
	var total int64
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("package archive: %v", err)
		}
		if n >= MaxEntries {
			return nil, fmt.Errorf("package archive has more than %d entries", MaxEntries)
		}
		name := strings.TrimSuffix(hdr.Name, "/")
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("package archive: %s: only regular files are allowed (type %q)", hdr.Name, hdr.Typeflag)
		}
		clean, err := pkgsrc.Clean(name)
		if err != nil || clean != name || clean == "." {
			return nil, fmt.Errorf("package archive: invalid path %q", hdr.Name)
		}
		if hdr.Size > MaxEntrySize {
			return nil, fmt.Errorf("package archive: %s is larger than %d MiB", name, MaxEntrySize>>20)
		}
		total += hdr.Size
		if total > MaxTotalSize {
			return nil, fmt.Errorf("package archive expands to more than %d MiB", MaxTotalSize>>20)
		}
		body, err := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if err != nil {
			return nil, fmt.Errorf("package archive: %s: %v", name, err)
		}
		if int64(len(body)) != hdr.Size {
			return nil, fmt.Errorf("package archive: %s: truncated", name)
		}
		if err := fsys.add(name, body, hdr.Mode&0o111 != 0); err != nil {
			return nil, fmt.Errorf("package archive: %v", err)
		}
	}
	// Trailing garbage after the tar stream would make two different
	// blobs extract to the same tree; the digest covers it anyway, but
	// reject it so archives stay canonical.
	if _, err := io.Copy(io.Discard, io.LimitReader(zr, 1<<20)); err != nil {
		return nil, fmt.Errorf("package archive: %v", err)
	}
	return fsys, nil
}

// Open reads a package from a local archive file.
func Open(file string) (*pkgsrc.Package, error) {
	st, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if st.Size() > MaxArchiveSize {
		return nil, fmt.Errorf("%s is larger than %d MiB", file, MaxArchiveSize>>20)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return Load(data, file)
}

// Load reads a package from archive bytes; source names it in messages.
func Load(data []byte, source string) (*pkgsrc.Package, error) {
	fsys, err := Extract(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", source, err)
	}
	return pkgsrc.FromFS(fsys, source, Digest(data))
}

// IsArchive reports whether a package reference names a local archive.
func IsArchive(ref string) bool {
	return strings.HasSuffix(path.Base(ref), Extension) || strings.HasSuffix(ref, ".tgz")
}
