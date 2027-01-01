package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// sourceMember is one file in an export source (a directory or an archive).
type sourceMember struct {
	// Name is the member's name as the source lists it (directory: the
	// entry name; zip: the member path with forward slashes).
	Name string
	Size int64
}

// exportSource is the seam over a planner-export storage backend: listing
// members is cheap and reads no content, and Open reads one member on
// demand. A seekable archive format other than zip can implement this
// interface without touching the index, storage or query code.
type exportSource interface {
	List() ([]sourceMember, error)
	Open(name string) (io.ReadCloser, error)
	Close() error
}

// dirSource is a planner-export directory.
type dirSource struct {
	root string
}

func (d *dirSource) List() ([]sourceMember, error) {
	entries, err := os.ReadDir(d.root)
	if err != nil {
		return nil, err
	}
	out := make([]sourceMember, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, sourceMember{Name: e.Name(), Size: info.Size()})
	}
	return out, nil
}

func (d *dirSource) Open(name string) (io.ReadCloser, error) {
	return os.Open(filepath.Join(d.root, name))
}

func (d *dirSource) Close() error { return nil }

// zipSource is a .zip archive read on demand through its central directory.
type zipSource struct {
	path   string
	f      *os.File
	reader *zip.Reader
	files  map[string]*zip.File
}

func openZipSource(path string) (*zipSource, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s is not a readable zip archive: %w", path, err)
	}
	// zstd-compressed zip members (WinZip method 93; PKWARE method 20).
	zr.RegisterDecompressor(zstd.ZipMethodWinZip, zstd.ZipDecompressor())
	zr.RegisterDecompressor(zstd.ZipMethodPKWare, zstd.ZipDecompressor())
	z := &zipSource{path: path, f: f, reader: zr, files: make(map[string]*zip.File, len(zr.File))}
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		z.files[zf.Name] = zf
	}
	return z, nil
}

func (z *zipSource) List() ([]sourceMember, error) {
	out := make([]sourceMember, 0, len(z.reader.File))
	for _, zf := range z.reader.File {
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		out = append(out, sourceMember{Name: zf.Name, Size: int64(zf.UncompressedSize64)})
	}
	return out, nil
}

func (z *zipSource) Open(name string) (io.ReadCloser, error) {
	zf, ok := z.files[name]
	if !ok {
		return nil, fmt.Errorf("member %q not found in %s", name, z.path)
	}
	return zf.Open()
}

func (z *zipSource) Close() error { return z.f.Close() }

// openSource opens a directory or a .zip archive. Stream-only archives are
// refused with an explanation: they have no index, so reading one member
// would mean reading every byte before it.
func openSource(path string) (exportSource, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return &dirSource{root: path}, nil
	}
	lower := strings.ToLower(path)
	for _, suffix := range []string{".tar.gz", ".tgz", ".tar"} {
		if strings.HasSuffix(lower, suffix) {
			return nil, fmt.Errorf("%s is a %s archive: it has no index and is not seekable "+
				"(reading one member means reading every byte before it); extract it and pass the "+
				"directory, or repack it as a .zip with \"export-prom pack\"", path, suffix)
		}
	}
	return openZipSource(path)
}

// readMemberAll opens and reads one member fully.
func readMemberAll(src exportSource, name string) ([]byte, error) {
	rc, err := src.Open(name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: reading member: %w", name, err)
	}
	return b, nil
}

// readMemberForHeader reads a small prefix of a member, enough for the JSON
// header (metric name, status, resultType). If the value is completely read,
// truncated is false. If size is 0 (unknown), it reads up to max bytes.
func readMemberPrefix(src exportSource, name string, size int64, max int) ([]byte, bool, error) {
	rc, err := src.Open(name)
	if err != nil {
		return nil, false, err
	}
	defer rc.Close()
	limit := int64(max)
	truncated := false
	if size > 0 {
		if size <= limit {
			limit = size
		} else {
			truncated = true
		}
	}
	data, err := io.ReadAll(io.LimitReader(rc, limit))
	if err != nil {
		return nil, false, err
	}
	if size <= 0 && len(data) == max {
		// Unknown size and filled the sample: assume more may exist and let
		// the caller retry with a full read if parsing needs more.
		truncated = true
	}
	return data, truncated, nil
}
