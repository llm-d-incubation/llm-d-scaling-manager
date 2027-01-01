package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sort"
	"syscall"
	"time"

	"github.com/prometheus/prometheus/model/labels"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "pack" {
		os.Exit(runPack(os.Args[2:]))
	}
	os.Exit(runServer(os.Args[1:]))
}

func runServer(args []string) int {
	fs := flag.NewFlagSet("export-prom", flag.ContinueOnError)
	var (
		dir          string
		listen       string
		listenAny    bool
		lookbackStr  string
		sliceDur     time.Duration
		cacheMB      int
		maxDecodes   int
		memLimitMB   int
		allowMissing bool
		logQueries   string
		preflight    bool
	)
	fs.StringVar(&dir, "dir", "", "planner-export directory or .zip archive (required)")
	fs.StringVar(&listen, "listen", "127.0.0.1:9092", "listen address (loopback only unless --listen-any)")
	fs.BoolVar(&listenAny, "listen-any", false, "allow a non-loopback listen address")
	fs.StringVar(&lookbackStr, "lookback", "", "lookback delta (default: converter's rule from the pooled gap histogram measured over all files)")
	fs.DurationVar(&sliceDur, "slice", time.Hour, "query_range slice length (0 disables slicing)")
	fs.IntVar(&cacheMB, "cache-mb", 256, "decoded-chunk LRU size in MB of real accounted bytes (0 disables caching)")
	fs.IntVar(&maxDecodes, "max-decodes", 4, "maximum concurrent chunk decodes")
	fs.IntVar(&memLimitMB, "mem-limit-mb", 2560, "Go runtime memory limit in MB via debug.SetMemoryLimit (0 disables; ignored when GOMEMLIMIT is set)")
	fs.BoolVar(&allowMissing, "allow-missing-chunks", false, "warn and continue when a metric lacks a chunk file")
	fs.StringVar(&logQueries, "log-queries", "", "append every query request as one JSON line to this file")
	fs.BoolVar(&preflight, "preflight", false, "full scan: print metric names, chunk count and coverage, series count and exit")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: export-prom --dir <dir|zip> [flags]\n       export-prom pack --in <dir|tgz|tar.gz|tar> --out <file.zip> [flags]\n\nflags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "export-prom: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "export-prom: --dir is required")
		return 2
	}
	if err := checkLoopback(listen, listenAny); err != nil {
		fmt.Fprintf(os.Stderr, "export-prom: %v\n", err)
		return 2
	}
	if sliceDur < 0 {
		fmt.Fprintf(os.Stderr, "export-prom: --slice must not be negative\n")
		return 2
	}
	if cacheMB < 0 {
		fmt.Fprintf(os.Stderr, "export-prom: --cache-mb must not be negative\n")
		return 2
	}
	if maxDecodes < 1 {
		fmt.Fprintf(os.Stderr, "export-prom: --max-decodes must be at least 1\n")
		return 2
	}
	if memLimitMB < 0 {
		fmt.Fprintf(os.Stderr, "export-prom: --mem-limit-mb must not be negative\n")
		return 2
	}

	src, err := openSource(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "export-prom: %v\n", err)
		return 1
	}
	defer src.Close()

	idx, err := buildIndexWithDecodes(src, dir, allowMissing, maxDecodes, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "export-prom: %v\n", err)
		return 1
	}
	idx.report(os.Stderr)
	if preflight {
		if err := runPreflight(src, idx, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "export-prom: preflight: %v\n", err)
			return 1
		}
		return 0
	}

	var lookback time.Duration
	if lookbackStr != "" {
		d, err := parseLookbackFlag(lookbackStr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "export-prom: %v\n", err)
			return 2
		}
		lookback = d
	} else {
		res, err := computeLookback(src, idx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "export-prom: lookback: %v\n", err)
			return 1
		}
		lookback = res.Delta
		printLookback(os.Stderr, res)
	}
	fmt.Fprintf(os.Stderr, "export-prom: lookback %ds\n", int64(lookback/time.Second))
	warnLookback(os.Stderr, idx, lookback)
	fmt.Fprintf(os.Stderr, "export-prom: indexed %d metrics from %d files (%d chunks) in %s\n",
		len(idx.names), idx.totalFiles, len(idx.chunkStarts), idx.indexDuration.Round(time.Millisecond))
	applyMemoryLimit(memLimitMB, os.LookupEnv, debug.SetMemoryLimit, os.Stderr)

	store := newExportStoreWithDecodes(src, idx, cacheMB, lookback, maxDecodes)
	qs := newQueryState(store, lookback, sliceDur)
	if err := runSelfCheck(context.Background(), qs, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "export-prom: %v\n", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "export-prom: self-check ok")
	idx.banner(os.Stderr)

	var qlog *queryRequestLogger
	if logQueries != "" {
		qlog, err = openQueryLogger(logQueries)
		if err != nil {
			fmt.Fprintf(os.Stderr, "export-prom: --log-queries: %v\n", err)
			return 1
		}
		defer qlog.Close()
	}
	missing := newMissingTracker()
	api := newAPIServer(qs, qlog, missing)
	httpSrv := &http.Server{Handler: api, ReadHeaderTimeout: 30 * time.Second}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "export-prom: listen %s: %v\n", listen, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "export-prom: listening on %s\n", ln.Addr().String())

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(ln) }()
	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "export-prom: serve: %v\n", err)
			missing.report(os.Stdout)
			return 1
		}
	case <-sigCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = httpSrv.Shutdown(shutdownCtx)
		cancel()
	}
	missing.report(os.Stdout)
	return 0
}

// applyMemoryLimit sets the Go runtime soft memory limit from --mem-limit-mb
// unless GOMEMLIMIT is set in the environment (which takes precedence), and
// prints what it did at startup.
func applyMemoryLimit(memLimitMB int, lookup func(string) (string, bool), setLimit func(int64) int64, w io.Writer) {
	if _, ok := lookup("GOMEMLIMIT"); ok {
		fmt.Fprintln(w, "export-prom: memory limit: GOMEMLIMIT is set in the environment; --mem-limit-mb ignored")
		return
	}
	if memLimitMB == 0 {
		fmt.Fprintln(w, "export-prom: memory limit disabled (--mem-limit-mb 0)")
		return
	}
	setLimit(int64(memLimitMB) << 20)
	fmt.Fprintf(w, "export-prom: memory limit %d MiB\n", memLimitMB)
}

func checkLoopback(addr string, allowAny bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --listen address %q: %w", addr, err)
	}
	if allowAny || host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing to listen on non-loopback address %q without --listen-any", addr)
	}
	return nil
}

// runPreflight is the explicit opt-in full scan: it reads every member to
// collect distinct label sets and prints the export summary.
func runPreflight(src exportSource, idx *exportIndex, out io.Writer) error {
	keys := make([]string, 0, len(idx.groups))
	for k := range idx.groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	series := map[string]bool{}
	anySamples := false
	for _, k := range keys {
		g := idx.groups[k]
		for _, ref := range g.chunks {
			rc, err := src.Open(ref.raw)
			if err != nil {
				return err
			}
			parsed, err := parseMemberStream(rc, streamOptions{
				wantLabels:     true,
				expectedMetric: g.name,
				onLabelSet: func(ls labels.Labels) {
					series[ls.String()] = true
				},
			})
			rc.Close()
			if err != nil {
				return fmt.Errorf("%s: %w", ref.raw, err)
			}
			if parsed.HasSamples {
				anySamples = true
			}
		}
	}
	fmt.Fprintf(out, "export-prom: export %s\n", idx.label)
	fmt.Fprintf(out, "metrics (%d):\n", len(idx.names))
	for _, n := range idx.names {
		fmt.Fprintf(out, "  %s\n", n)
	}
	if idx.hasCoverage {
		from := time.UnixMilli(idx.coverageFrom).UTC()
		to := time.UnixMilli(idx.coverageTo).UTC()
		fmt.Fprintf(out, "chunks: %d (measured coverage %d..%d, %s .. %s)\n",
			len(idx.chunkStarts), idx.coverageFrom/1000, idx.coverageTo/1000,
			from.Format(time.RFC3339), to.Format(time.RFC3339))
	} else {
		fmt.Fprintf(out, "chunks: %d (no measured coverage: no samples)\n", len(idx.chunkStarts))
	}
	fmt.Fprintf(out, "files: %d\n", idx.totalFiles)
	fmt.Fprintf(out, "series: %d\n", len(series))
	if !anySamples {
		fmt.Fprintln(out, "samples: none")
		return errors.New("no sample in any file")
	}
	fmt.Fprintln(out, "samples: present")
	return nil
}
