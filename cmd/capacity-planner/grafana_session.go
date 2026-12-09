package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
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
type grafanaSession struct {
	base http.RoundTripper
	host string
	// rotateURL is Grafana's rotate endpoint; "" when the Prometheus URL is
	// not under Grafana's /api/datasources/, and no rotation is asked.
	rotateURL string
	file      string
	warn      io.Writer

	// mu guards value and wroteFailed, and is held across the file's
	// rewrite, so the file always ends with the newest value.
	mu          sync.Mutex
	value       string
	wroteFailed bool
	// rotating lets one request at a time rotate the session: the others
	// wait, then ask with the value it got.
	rotating sync.Mutex
}

// newGrafanaSession is a grafanaSession for the Prometheus URL u, holding
// value, read from file.
func newGrafanaSession(base http.RoundTripper, u *url.URL, file, value string, warn io.Writer) *grafanaSession {
	s := &grafanaSession{base: base, host: u.Host, file: file, value: value, warn: warn}
	if i := strings.Index(u.Path, "/api/datasources/"); i >= 0 {
		s.rotateURL = (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path[:i] + grafanaRotatePath}).String()
	}
	return s
}

// current is the session's value now.
func (s *grafanaSession) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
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
	r, err := http.NewRequestWithContext(req.Context(), http.MethodPost, s.rotateURL, http.NoBody)
	if err != nil {
		return false
	}
	resp, err := s.send(r, sent)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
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
	if err != nil && !s.wroteFailed {
		s.wroteFailed = true
		fmt.Fprintf(s.warn, "capacity-planner: warning: --grafana-cookie-file %s: Grafana rotated the session, "+
			"and the new value could not be written back (%v); a restart will need a fresh cookie\n", s.file, err)
	}
}
