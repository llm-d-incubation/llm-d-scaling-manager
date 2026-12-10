package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/prometheus/common/model"
)

// The window cache on disk: serve keeps what it read of each Prometheus
// window (heldWindow) in a file of its own, so that a restart reads only
// the cycles since the last one kept. The files hold the cluster's
// metrics as the signed-in user read them, and nothing else: no cookie, no
// token, and of the Prometheus URL only its scheme and host. They live in
// the user's own cache directory, owner-only, and a file that does not
// read back whole is dropped, with a line on stderr, and the window read
// in full.

// windowFileSchema is the window file's layout; a file of another is
// dropped.
const windowFileSchema = 1

// windowCacheSub is the cache directory's path under the user's cache
// directory (os.UserCacheDir).
var windowCacheSub = filepath.Join("capacity-planner", "windows")

// maxWindowFile bounds what a window file may gunzip to: a day at a 15 s
// step of a large fleet, a little over the samples a capture may hold.
const maxWindowFile = 4 << 30

// windowFile is a window file's content.
type windowFile struct {
	Schema int `json:"schema"`
	// Source is the Prometheus' scheme and host (redactedURL): the file's
	// name is the hash of the URL's path too, which names the data source.
	Source    string       `json:"source"`
	Namespace string       `json:"namespace"`
	SavedAt   time.Time    `json:"savedAt"`
	To        time.Time    `json:"to"`
	Ranges    []*heldRange `json:"ranges"`
}

// defaultWindowCacheDir is where the window cache lives without
// --cache-dir: the user's own cache directory.
func defaultWindowCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, windowCacheSub), nil
}

// windowKeyOf names the window of a Prometheus and namespace: its scheme,
// host and path (a Grafana data source's UID is in its path), never its
// user, password or query, where a credential may be.
func windowKeyOf(prom, namespace string) string {
	u, err := url.Parse(prom)
	src := prom
	if err == nil {
		src = (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
	}
	h := sha256.Sum256([]byte(src + "\x00" + namespace))
	return hex.EncodeToString(h[:16])
}

// windowFileOf is the file the window of prom and namespace is kept in,
// under dir.
func windowFileOf(dir, prom, namespace string) string {
	return filepath.Join(dir, windowKeyOf(prom, namespace)+".json.gz")
}

// load reads h's disk copy, once, into what h holds, where it is the
// window of prom and namespace and reads back whole; a copy that does not
// is removed, with a line to warn.
func (h *heldWindow) load(prom, namespace string, warn io.Writer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loaded || h.file == "" {
		return
	}
	h.loaded = true
	w, err := readWindowFile(h.file, prom, namespace)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return
	case err != nil:
		fmt.Fprintf(warn, "capacity-planner: window cache %s: dropped (%v); the window is read in full\n", h.file, err)
		_ = os.Remove(h.file)
		return
	}
	for _, r := range w.Ranges {
		h.ranges[r.key()] = r
	}
	h.to, h.at, h.fromDisk = w.To, w.SavedAt, true
}

// readWindowFile reads and checks the window file at path.
func readWindowFile(path, prom, namespace string) (*windowFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("not gzip: %w", err)
	}
	var w windowFile
	dec := json.NewDecoder(io.LimitReader(gz, maxWindowFile))
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("unreadable: %w", err)
	}
	if err := w.check(prom, namespace); err != nil {
		return nil, err
	}
	return &w, nil
}

// check refuses a window file that is not the window of prom and
// namespace, in this layout, with its samples on its ranges' grids.
func (w *windowFile) check(prom, namespace string) error {
	switch {
	case w.Schema != windowFileSchema:
		return fmt.Errorf("layout %d, want %d", w.Schema, windowFileSchema)
	case w.Source != redactedURL(prom) || w.Namespace != namespace:
		return fmt.Errorf("another window's (%s, namespace %s)", w.Source, w.Namespace)
	case w.To.IsZero() || w.SavedAt.IsZero():
		return errors.New("no end or no time saved")
	}
	for _, r := range w.Ranges {
		if err := r.check(); err != nil {
			return fmt.Errorf("query %q: %w", r.Query, err)
		}
	}
	return nil
}

// check refuses a held range whose samples are not on its grid, in
// order, within its span.
func (r *heldRange) check() error {
	if r == nil || r.StepMS <= 0 || r.To.Before(r.From) {
		return errors.New("no step, or a span that ends before it starts")
	}
	lo, hi := model.TimeFromUnixNano(r.From.UnixNano()), model.TimeFromUnixNano(r.To.UnixNano())
	ok := func(prev, t model.Time, first bool) bool {
		return t >= lo && t <= hi && (int64(t)-int64(lo))%r.StepMS == 0 && (first || t > prev)
	}
	for _, s := range r.Streams {
		if s == nil {
			return errors.New("an empty series")
		}
		for i, v := range s.Values {
			if !ok(s.Values[max(i-1, 0)].Timestamp, v.Timestamp, i == 0) {
				return fmt.Errorf("a sample at %s off its grid or out of order", v.Timestamp.Time().UTC().Format(time.RFC3339))
			}
		}
		for i, v := range s.Histograms {
			if !ok(s.Histograms[max(i-1, 0)].Timestamp, v.Timestamp, i == 0) {
				return fmt.Errorf("a histogram at %s off its grid or out of order", v.Timestamp.Time().UTC().Format(time.RFC3339))
			}
		}
	}
	return nil
}

// save writes what h holds to its file, owner-only, replacing it whole:
// a write that fails leaves the old one and says so on warn.
func (h *heldWindow) save(prom, namespace string, warn io.Writer) {
	h.mu.Lock()
	if h.file == "" {
		h.mu.Unlock()
		return
	}
	w := windowFile{Schema: windowFileSchema, Source: redactedURL(prom), Namespace: namespace, SavedAt: h.at.UTC(), To: h.to}
	for _, r := range h.ranges {
		w.Ranges = append(w.Ranges, r)
	}
	file := h.file
	h.mu.Unlock()
	if err := writePrivateFile(file, func(out io.Writer) error {
		gz := gzip.NewWriter(out)
		if err := json.NewEncoder(gz).Encode(&w); err != nil {
			return err
		}
		return gz.Close()
	}); err != nil {
		fmt.Fprintf(warn, "capacity-planner: window cache %s: not written (%v); the window is still held in memory\n", file, err)
	}
}

// writePrivateFile writes path whole, owner-only, in a directory made
// owner-only: beside it first, then renamed over it.
func writePrivateFile(path string, write func(io.Writer) error) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// knownDataSources is the file serve keeps the Grafana data source it found
// in (captureFlags.grafanaKnown), in the window cache directory, so that a
// start on an ended Grafana session still serves: "" without --grafana,
// with --no-cache, or where the user has no cache directory.
func (f *serveFlags) knownDataSources() string {
	if f.window.grafana == "" || f.noCache {
		return ""
	}
	dir := f.cacheDir
	if dir == "" {
		var err error
		if dir, err = defaultWindowCacheDir(); err != nil {
			return ""
		}
	}
	return filepath.Join(dir, knownDataSourcesFile)
}

// windowCacheLine is what serve says of its window cache on start: where
// it is, how many windows it holds and how old the newest is, or that it
// is off.
func windowCacheLine(dir string, now time.Time) string {
	if dir == "" {
		return "capacity-planner: window cache off (--no-cache, or no user cache directory): a restart reads every Prometheus window in full"
	}
	entries, _ := filepath.Glob(filepath.Join(dir, "*.json.gz"))
	var newest time.Time
	for _, e := range entries {
		if fi, err := os.Stat(e); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
	}
	age := "empty"
	if len(entries) > 0 {
		age = fmt.Sprintf("%d windows, the newest written %s ago", len(entries), now.Sub(newest).Round(time.Second))
	}
	return fmt.Sprintf("capacity-planner: window cache in %s (%s); it holds the cluster's metrics as read, "+
		"never a cookie or token: delete the directory, or pass --no-cache, to keep none", dir, age)
}

// windowCache is the window cache directory serve keeps Prometheus windows
// in: --cache-dir, else the user's cache directory's; "" with --no-cache or
// no --prometheus, or where the user has no cache directory (no HOME):
// serve's start line then says the cache is off.
func (f *serveFlags) windowCache() (string, error) {
	switch {
	case f.noCache && f.cacheDir != "":
		return "", usagef("--cache-dir and --no-cache: give one")
	case f.noCache || f.window.prometheus == "":
		return "", nil
	case f.cacheDir != "":
		return filepath.Abs(f.cacheDir)
	}
	dir, err := defaultWindowCacheDir()
	if err != nil {
		return "", nil
	}
	return dir, nil
}
