package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource"
)

// grafanaSessionCookie is the cookie Grafana keeps a browser's session in
// (its login_cookie_name, by default).
const grafanaSessionCookie = "grafana_session"

// grafanaRotatePath is Grafana's endpoint that rotates a session, relative
// to Grafana's root.
const grafanaRotatePath = "/api/user/auth-tokens/rotate"

// grafanaNeedsRotation is the messageId of the 401 a Grafana answers when
// the session is valid but due for rotation: the browser then rotates it
// and asks again, and so does grafanaSession.
const grafanaNeedsRotation = "session.token.rotate"

// grafanaSessionEnded is how a refused session is named in its error: a 401
// that asks for no rotation, or one whose rotation Grafana refused, is a
// session Grafana no longer knows. The panel reads these words to say what to
// do (pvErrWords).
const grafanaSessionEnded = "the Grafana session ended"

// readGrafanaSession reads --grafana-cookie-file: the grafana_session value
// alone, grafana_session=<value>, or a "Cookie: ..." line that holds it. No
// error quotes the file's contents.
func readGrafanaSession(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", usageError{err}
	}
	v := parseGrafanaSession(string(b))
	if v == "" {
		return "", usagef("--grafana-cookie-file %s holds no %s value: paste the cookie's value, "+
			"%s=<value>, or the browser's Cookie header", path, grafanaSessionCookie, grafanaSessionCookie)
	}
	return v, nil
}

// parseGrafanaSession is the grafana_session value in s ("" when there is
// none, or it is not a valid cookie value).
func parseGrafanaSession(s string) string {
	s = strings.TrimSpace(s)
	if name, rest, ok := strings.Cut(s, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "cookie") {
		s = rest
	}
	v := s
	// A bare value may itself hold "=" (base64 padding): pairs only when
	// the cookie is named, or there are several.
	if strings.Contains(s, grafanaSessionCookie+"=") || strings.Contains(s, ";") {
		v = ""
		for _, part := range strings.Split(s, ";") {
			if name, value, ok := strings.Cut(strings.TrimSpace(part), "="); ok && name == grafanaSessionCookie {
				v = value
			}
		}
	}
	v = strings.Trim(strings.TrimSpace(v), `"`)
	for _, c := range []byte(v) {
		// RFC 6265 cookie-octet.
		if c <= ' ' || c >= 0x7f || c == '"' || c == ',' || c == ';' || c == '\\' {
			return ""
		}
	}
	return v
}

// grafanaSession sends the grafana_session cookie on https requests to
// Grafana's own host only, as bearer sends a token, and keeps the session
// alive as Grafana rotates it: it takes each rotated value Grafana sets on a
// response, and on a 401 that asks for rotation it rotates the session
// itself and asks again, once. Each new value is used from the next request
// on and written back to the file, so a restart keeps the session.
//
// The file is read again whenever it changes (its size or modification
// time), before a request is sent: a fresh cookie pasted into it reaches a
// running server on its next request, with no restart, and a second server
// on the same file takes the value the first one rotated to, rather than
// sending the value it retired.
type grafanaSession struct {
	base http.RoundTripper
	host string
	// rotateURL is Grafana's rotate endpoint; "" when the Prometheus URL is
	// not under Grafana's /api/datasources/, and no rotation is asked.
	rotateURL string
	file      string
	warn      io.Writer

	// mu guards value, seen and wroteFailed, and is held across the file's
	// rewrite and its reading, so the file always ends with the newest value.
	mu          sync.Mutex
	value       string
	wroteFailed bool
	// seen is the file as last read or written (fileStamp): a stamp that
	// differs is a file someone changed.
	seen fileStamp
	// rotating lets one request at a time rotate the session: the others
	// wait, then ask with the value it got.
	rotating sync.Mutex
}

// newGrafanaSession is a grafanaSession for the Prometheus URL u, holding
// value, read from file.
func newGrafanaSession(base http.RoundTripper, u *url.URL, file, value string, warn io.Writer) *grafanaSession {
	s := &grafanaSession{base: base, host: u.Host, file: file, value: value, warn: warn, seen: stampOf(file)}
	if i := strings.Index(u.Path, "/api/datasources/"); i >= 0 {
		s.rotateURL = (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path[:i] + grafanaRotatePath}).String()
	}
	return s
}

// fileStamp is what says a file changed: its size and modification time.
type fileStamp struct {
	size int64
	mod  time.Time
	ok   bool
}

// stampOf is path's stamp; not ok where it cannot be read.
func stampOf(path string) fileStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{size: fi.Size(), mod: fi.ModTime(), ok: true}
}

// current is the session's value now: the file's, where it changed since it
// was last read or written and holds a value (reload).
func (s *grafanaSession) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reload()
	return s.value
}

// reload takes the file's value where the file changed since it was last
// read or written, and says so once on warn, without the value. A file that
// is gone, cannot be read or holds no value leaves the session as it is.
// mu is held.
func (s *grafanaSession) reload() {
	st := stampOf(s.file)
	if !st.ok || st == s.seen {
		return
	}
	b, err := os.ReadFile(s.file)
	if err != nil {
		return
	}
	s.seen = st
	v := parseGrafanaSession(string(b))
	if v == "" || v == s.value {
		return
	}
	s.value = v
	fmt.Fprintf(s.warn, "capacity-planner: --grafana-cookie-file %s changed: the next request sends the session it holds now\n", s.file)
}

// RoundTrip implements http.RoundTripper.
func (s *grafanaSession) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != schemeHTTPS || !strings.EqualFold(req.URL.Host, s.host) {
		return s.base.RoundTrip(req)
	}
	sent := s.current()
	resp, err := s.send(req, sent)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || s.rotateURL == "" {
		return resp, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	var body struct {
		MessageID string `json:"messageId"`
	}
	if json.Unmarshal(b, &body) != nil || body.MessageID != grafanaNeedsRotation {
		return resp, nil
	}
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return resp, nil // cannot be asked again
	}
	if !s.rotate(req, sent) {
		return resp, nil
	}
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		if retry.Body, err = req.GetBody(); err != nil {
			return resp, nil
		}
	}
	return s.send(retry, s.current())
}

// send sends req with the cookie value, and takes the value a response
// sets.
func (s *grafanaSession) send(req *http.Request, value string) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Del("Cookie")
	req.AddCookie(&http.Cookie{Name: grafanaSessionCookie, Value: value})
	resp, err := s.base.RoundTrip(req)
	if err == nil {
		s.take(resp)
	}
	return resp, err
}

// rotate asks Grafana to rotate the session sent, unless another request
// already has; it reports whether there is a value to ask again with.
func (s *grafanaSession) rotate(req *http.Request, sent string) bool {
	s.rotating.Lock()
	defer s.rotating.Unlock()
	if s.current() != sent {
		return true
	}
	return s.postRotate(req.Context(), sent) == nil
}

// postRotate POSTs Grafana's rotate endpoint with the value sent; the new
// value Grafana sets is taken (send). rotating is held. Its error names the
// status, never the value.
func (s *grafanaSession) postRotate(ctx context.Context, sent string) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.rotateURL, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := s.send(r, sent)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w: the rotate endpoint answered %s", errGrafanaRotateRefused, resp.Status)
	}
	return fmt.Errorf("the rotate endpoint answered %s", resp.Status)
}

// errGrafanaRotateRefused is a rotation Grafana refused the session: a 401,
// the session revoked or expired. Only it ends a session; any other
// failure (a network error, a timeout, a 5xx) says nothing of the session.
var errGrafanaRotateRefused = errors.New("the session was refused (revoked or expired)")

// grafanaKeepAliveEvery is how often serve rotates its Grafana session
// whether or not anything asks with it: under Grafana's
// token_rotation_interval_minutes (10 by default). A session is otherwise
// rotated only when a request is answered with a rotation, so an idle panel
// sent nothing, and Grafana retired the unrotated session within the hour.
var grafanaKeepAliveEvery = 5 * time.Minute

// grafanaRotateTimeout bounds one keep-alive rotation. The rotation is sent
// on the transport, under no client timeout: on a connection a network blip
// left dead it would otherwise wait for the operating system to give up.
var grafanaRotateTimeout = 30 * time.Second

// grafanaRetryFirst is the wait before the first retry of a keep-alive
// rotation that failed with the session kept; each retry waits twice the
// last, up to the keep-alive interval. A short first wait catches a
// rotation Grafana took whose answer was lost, while Grafana still accepts
// the value it retired.
var grafanaRetryFirst = 5 * time.Second

// keepAlive rotates the session once each interval every until ctx ends, so a server
// nothing asks with keeps its session; each new value is written back to
// the file (update). It rotates the value the file holds now (current), so
// a fresh paste, or a value another server rotated to, is the one kept
// alive. A session with no rotate endpoint is left as it is.
//
// Only a rotation Grafana refuses (errGrafanaRotateRefused: a 401) ends the
// session. Any other failure, a network error or a timeout or a 5xx, keeps
// it, and the rotation is retried with backoff (grafanaRetryFirst, doubling,
// up to every). It says once on warn that it runs, and once per run of
// failures of one kind, never with the value.
func (s *grafanaSession) keepAlive(ctx context.Context, every time.Duration) {
	if s.rotateURL == "" || every <= 0 {
		return
	}
	fmt.Fprintf(s.warn, "capacity-planner: keeping the Grafana session alive: it is rotated every %v and each new value written to %s\n",
		every, s.file)
	t := time.NewTimer(every)
	defer t.Stop()
	said := "" // the kind of failure said last: "" after a rotation, "ended" or "kept"
	retry := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := s.keepAliveOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		wait := every
		switch {
		case err == nil:
			said, retry = "", 0
		case errors.Is(err, errGrafanaRotateRefused):
			retry = 0
			if said != "ended" {
				said = "ended"
				fmt.Fprintf(s.warn, "capacity-planner: %s: rotating it to keep it alive failed (%v); "+
					"paste a fresh %s cookie value into %s and the next rotation takes it\n",
					grafanaSessionEnded, err, grafanaSessionCookie, s.file)
			}
		default:
			retry = min(every, max(grafanaRetryFirst, 2*retry))
			wait = retry
			if said != "kept" {
				said = "kept"
				fmt.Fprintf(s.warn, "capacity-planner: rotating the Grafana session to keep it alive failed (%v); "+
					"the session is kept, and the rotation retried, first in %v\n", err, wait)
			}
		}
		t.Reset(wait)
	}
}

// keepAliveOnce is one keep-alive rotation of the value the file holds
// now, under grafanaRotateTimeout.
func (s *grafanaSession) keepAliveOnce(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, grafanaRotateTimeout)
	defer cancel()
	s.rotating.Lock()
	defer s.rotating.Unlock()
	return s.postRotate(ctx, s.current())
}

// grafanaSessionOf is the session hc signs in with (capture's httpClient):
// nil where hc is nil or signs in another way.
func grafanaSessionOf(hc *http.Client) *grafanaSession {
	if hc == nil {
		return nil
	}
	check, ok := hc.Transport.(accessCheck)
	if !ok {
		return nil
	}
	s, _ := check.base.(*grafanaSession)
	return s
}

// take keeps the grafana_session value resp sets, if it sets a live one:
// an empty or expired cookie is Grafana deleting the session, not a new
// value, and is left to the 401 that follows.
func (s *grafanaSession) take(resp *http.Response) {
	for _, c := range resp.Cookies() {
		if c.Name != grafanaSessionCookie || c.Value == "" || c.MaxAge < 0 ||
			(!c.Expires.IsZero() && c.Expires.Before(time.Now())) || parseGrafanaSession(c.Value) != c.Value {
			continue
		}
		s.update(c.Value)
	}
}

// update makes v the session's value and writes it to the file, under mu:
// no request sends the old value once update returns. A file that cannot
// be written is warned about once, without the value, and the session
// goes on in memory.
func (s *grafanaSession) update(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v == s.value {
		return
	}
	s.value = v
	err := writeFileAtomic(s.file, func(w io.Writer) error {
		_, err := io.WriteString(w, v+"\n")
		return err
	})
	if err == nil {
		s.seen = stampOf(s.file)
	}
	if err != nil && !s.wroteFailed {
		s.wroteFailed = true
		fmt.Fprintf(s.warn, "capacity-planner: warning: --grafana-cookie-file %s: Grafana rotated the session, "+
			"and the new value could not be written back (%v); a restart will need a fresh cookie\n", s.file, err)
	}
}

// grafanaPrometheusType is the type Grafana gives a Prometheus data source.
const grafanaPrometheusType = "prometheus"

// grafanaProxyPath is the path, under Grafana's root, of the data-source
// proxy by UID: the Prometheus API lives under it.
const grafanaProxyPath = "/api/datasources/proxy/uid/"

// maxGrafanaListing bounds the data-source listing read.
const maxGrafanaListing = 8 << 20

// grafanaDataSource is a data source as Grafana lists it.
type grafanaDataSource struct {
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	IsDefault bool   `json:"isDefault"`
}

// resolveGrafana turns --grafana into --prometheus: the proxy URL of the
// Prometheus data source Grafana lists (pickGrafanaDataSource), with the
// client that listed it, so the listing and every query share one session
// and its rotations. It writes the data source it picked to warn. Without
// --grafana it changes nothing.
func (f *captureFlags) resolveGrafana(ctx context.Context, warn io.Writer) error {
	switch {
	case f.grafanaClient != nil:
		return nil // resolved already
	case f.grafana == "" && f.grafanaDataSource != "":
		return usagef("--grafana-datasource is for --grafana")
	case f.grafana == "":
		return nil
	case f.prometheus != "":
		return usagef("--grafana and --prometheus both name where to read from; give one (--grafana finds the Prometheus data source itself)")
	}
	u, err := url.Parse(f.grafana)
	if err != nil || u.Scheme != schemeHTTPS || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return usagef("--grafana %s is not an https URL: give Grafana's https base URL, such as https://grafana.example.com", redactedURL(f.grafana))
	}
	root := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: strings.TrimRight(u.Path, "/")}).String()
	// A path under /api/datasources/ tells the session where Grafana's
	// rotate endpoint is.
	hc, err := f.httpClient(root+"/api/datasources/", warn)
	if err != nil {
		return err
	}
	sources, err := grafanaDataSources(ctx, hc, root)
	if err != nil {
		if f.grafanaKnown == "" || !errors.Is(err, whatifsource.ErrGrafanaSession) {
			return err
		}
		// A server started on an ended session: the panel says so and a
		// fresh paste reaches it, but only once it runs, on a data source.
		ds, ok := knownDataSource(f.grafanaKnown, root, f.grafanaDataSource)
		if !ok {
			return fmt.Errorf("%w; serve has not started: it finds the data source through the session, and no earlier start "+
				"left one in %s to start on, so start it again once the file holds a fresh value", err, f.grafanaKnown)
		}
		fmt.Fprintf(warn, "capacity-planner: %s before serve started: serving on the data source found last, %q (uid %s); "+
			"paste a fresh %s cookie value into %s and the next request reads it, no restart needed\n",
			grafanaSessionEnded, ds.Name, ds.UID, grafanaSessionCookie, f.cookieFile)
		f.prometheus = root + grafanaProxyPath + url.PathEscape(ds.UID)
		f.grafanaClient = hc
		return nil
	}
	ds, err := pickGrafanaDataSource(sources, f.grafanaDataSource, u.Host)
	if err != nil {
		return err
	}
	fmt.Fprintf(warn, "capacity-planner: reading Prometheus through Grafana's data source %q (uid %s)\n", ds.Name, ds.UID)
	f.prometheus = root + grafanaProxyPath + url.PathEscape(ds.UID)
	f.grafanaClient = hc
	if f.grafanaKnown != "" {
		if err := keepDataSource(f.grafanaKnown, root, f.grafanaDataSource, ds); err != nil {
			fmt.Fprintf(warn, "capacity-planner: %s: the data source found is not kept (%v): a start on an ended session will stop\n", f.grafanaKnown, err)
		}
	}
	return nil
}

// knownDataSourcesFile is the file in serve's window cache directory that
// keeps the data source each Grafana and --grafana-datasource last found:
// names and UIDs, never a cookie or token.
const knownDataSourcesFile = "grafana-datasources.json"

// knownKey is the key of the data source found at Grafana root for want,
// --grafana-datasource.
func knownKey(root, want string) string { return root + " " + want }

// knownDataSource is the data source keepDataSource kept in file for root
// and want; false where none was, or the file does not read.
func knownDataSource(file, root, want string) (grafanaDataSource, bool) {
	b, err := os.ReadFile(file)
	if err != nil {
		return grafanaDataSource{}, false
	}
	var known map[string]grafanaDataSource
	if json.Unmarshal(b, &known) != nil {
		return grafanaDataSource{}, false
	}
	ds, ok := known[knownKey(root, want)]
	return ds, ok && ds.UID != ""
}

// keepDataSource keeps ds in file as the data source found at root for
// want, beside the others it holds, owner-only (writePrivateFile).
func keepDataSource(file, root, want string, ds grafanaDataSource) error {
	known := map[string]grafanaDataSource{}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &known)
	}
	if known == nil {
		known = map[string]grafanaDataSource{}
	}
	if known[knownKey(root, want)] == ds {
		return nil
	}
	known[knownKey(root, want)] = ds
	b, err := json.Marshal(known)
	if err != nil {
		return err
	}
	return writePrivateFile(file, func(w io.Writer) error {
		_, err := w.Write(b)
		return err
	})
}

// grafanaDataSources is the data sources Grafana at root lists, from
// /api/datasources; where Grafana refuses that list to the user (403: a
// Viewer may query a data source and not list them), from
// /api/frontend/settings, which Grafana's own pages start from and every
// signed-in user reads. A refusal is an access error, as a query's is.
func grafanaDataSources(ctx context.Context, hc *http.Client, root string) ([]grafanaDataSource, error) {
	check, ok := hc.Transport.(accessCheck)
	if !ok {
		return nil, errors.New("the Grafana client has no access check")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/api/datasources", http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	// Sent without the access check, which would turn the 403 into an error.
	resp, err := (&http.Client{Transport: check.base, Timeout: hc.Timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusForbidden {
		if err := check.refusal(req, resp); err != nil {
			return nil, err
		}
		var list []grafanaDataSource
		return list, decodeGrafanaListing(resp, &list)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, root+"/api/frontend/settings", http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if resp, err = hc.Do(req); err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && errors.Is(ue.Err, whatifsource.ErrPrometheusAccess) {
			return nil, ue.Err // the refusal, without the request the client wraps it in
		}
		return nil, err
	}
	var settings struct {
		DataSources map[string]grafanaDataSource `json:"datasources"`
		Default     string                       `json:"defaultDatasource"`
	}
	if err := decodeGrafanaListing(resp, &settings); err != nil {
		return nil, err
	}
	list := make([]grafanaDataSource, 0, len(settings.DataSources))
	for _, ds := range settings.DataSources {
		ds.IsDefault = ds.IsDefault || (settings.Default != "" && ds.Name == settings.Default)
		list = append(list, ds)
	}
	return list, nil
}

// decodeGrafanaListing reads resp's JSON into v, and closes its body.
func decodeGrafanaListing(resp *http.Response, v any) error {
	defer func() { _ = resp.Body.Close() }()
	where := resp.Request.URL.Host + resp.Request.URL.Path
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("listing Grafana's data sources: %s answered %s; is --grafana Grafana's base URL?", where, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxGrafanaListing)).Decode(v); err != nil {
		return fmt.Errorf("listing Grafana's data sources: %s answered no data-source list (%v); is --grafana Grafana's base URL?", where, err)
	}
	return nil
}

// pickGrafanaDataSource is the Prometheus data source to read among
// sources: the one want names, by UID or name, when given; else the only
// one; else the default one. Several and no default, or a want that names
// none, is a usage error that lists them; none at all is an error.
func pickGrafanaDataSource(sources []grafanaDataSource, want, host string) (grafanaDataSource, error) {
	var proms []grafanaDataSource
	for _, ds := range sources {
		if ds.Type == grafanaPrometheusType && ds.UID != "" {
			proms = append(proms, ds)
		}
	}
	slices.SortFunc(proms, func(a, b grafanaDataSource) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.UID, b.UID))
	})
	names := make([]string, len(proms))
	for i, ds := range proms {
		names[i] = fmt.Sprintf("%q (uid %s)", ds.Name, ds.UID)
	}
	if want != "" {
		for _, match := range []func(grafanaDataSource) bool{
			func(ds grafanaDataSource) bool { return ds.UID == want },
			func(ds grafanaDataSource) bool { return ds.Name == want },
		} {
			if i := slices.IndexFunc(proms, match); i >= 0 {
				return proms[i], nil
			}
		}
	}
	switch {
	case len(proms) == 0:
		return grafanaDataSource{}, fmt.Errorf("--grafana: Grafana at %s lists no Prometheus data source your user can see "+
			"(%d data sources of other types)", host, len(sources))
	case want != "":
		return grafanaDataSource{}, usagef("--grafana-datasource %q names no Prometheus data source at %s; give one of: %s",
			want, host, strings.Join(names, ", "))
	case len(proms) == 1:
		return proms[0], nil
	}
	if i := slices.IndexFunc(proms, func(ds grafanaDataSource) bool { return ds.IsDefault }); i >= 0 {
		return proms[i], nil
	}
	return grafanaDataSource{}, usagef("--grafana: Grafana at %s has %d Prometheus data sources and none is the default; "+
		"pick one with --grafana-datasource <name or UID>: %s", host, len(proms), strings.Join(names, ", "))
}
