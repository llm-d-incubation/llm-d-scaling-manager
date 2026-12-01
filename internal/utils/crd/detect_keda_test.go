package crd

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

// stubResourcer answers ServerResourcesForGroupVersion with a fixed result.
type stubResourcer struct {
	list  *metav1.APIResourceList
	err   error
	asked []string
}

func (s *stubResourcer) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	s.asked = append(s.asked, gv)
	return s.list, s.err
}

// TestDetectKEDA_OnlyAProofReadsAbsent pins the rule of issue #487: absent
// only on a 404 or a group-version served without ScaledObject; any error
// that is not a 404 reads present, so the KEDA path is kept.
func TestDetectKEDA_OnlyAProofReadsAbsent(t *testing.T) {
	gr := schema.GroupResource{Group: "keda.sh", Resource: "scaledobjects"}
	cases := []struct {
		name        string
		list        *metav1.APIResourceList
		err         error
		wantPresent bool
		wantErr     bool
	}{
		{name: "served with ScaledObject", list: apiList(KEDAGroupVersion, "ScaledJob", "ScaledObject"), wantPresent: true},
		{name: "404 for the group-version", err: apierrors.NewNotFound(gr, ""), wantPresent: false},
		{name: "served without ScaledObject", list: apiList(KEDAGroupVersion, "ScaledJob"), wantPresent: false},
		{name: "Forbidden", err: apierrors.NewForbidden(gr, "", errors.New("no discovery")), wantPresent: true, wantErr: true},
		{name: "server timeout", err: apierrors.NewTimeoutError("discovery", 1), wantPresent: true, wantErr: true},
		{name: "client deadline", err: errors.New("context deadline exceeded"), wantPresent: true, wantErr: true},
		{name: "service unavailable", err: apierrors.NewServiceUnavailable("starting"), wantPresent: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &stubResourcer{list: tc.list, err: tc.err}
			present, err := detectKEDA(s)
			if present != tc.wantPresent {
				t.Errorf("present = %v, want %v", present, tc.wantPresent)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want an error: %v", err, tc.wantErr)
			}
			if len(s.asked) != 1 || s.asked[0] != KEDAGroupVersion {
				t.Errorf("asked %v, want [%s]", s.asked, KEDAGroupVersion)
			}
		})
	}
}

// TestDetectKEDA_OverHTTP drives the real discovery client against a stub
// API server, so the mapping of a 403, a 404 and a hang onto errors is
// client-go's own, not the stub's.
func TestDetectKEDA_OverHTTP(t *testing.T) {
	const path = "/apis/" + KEDAGroupVersion
	status := func(w http.ResponseWriter, code int, reason metav1.StatusReason) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(metav1.Status{
			TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status:   metav1.StatusFailure, Code: int32(code), Reason: reason,
		})
	}
	cases := []struct {
		name        string
		handler     http.HandlerFunc
		wantPresent bool
		wantErr     bool
	}{
		{name: "served", wantPresent: true, handler: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != path {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(apiList(KEDAGroupVersion, "ScaledObject"))
		}},
		{name: "404 page not found", wantPresent: false, handler: func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}},
		{name: "403 Forbidden", wantPresent: true, wantErr: true, handler: func(w http.ResponseWriter, _ *http.Request) {
			status(w, http.StatusForbidden, metav1.StatusReasonForbidden)
		}},
		{name: "500", wantPresent: true, wantErr: true, handler: func(w http.ResponseWriter, _ *http.Request) {
			status(w, http.StatusInternalServerError, metav1.StatusReasonInternalError)
		}},
		{name: "hangs past the timeout", wantPresent: true, wantErr: true, handler: func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			// A short timeout, below DetectTimeout, is kept: the hang case
			// returns in 300 ms instead of DetectTimeout.
			present, err := DetectKEDA(&rest.Config{Host: srv.URL, Timeout: 300 * time.Millisecond})
			if present != tc.wantPresent {
				t.Errorf("present = %v, want %v (err %v)", present, tc.wantPresent, err)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want an error: %v", err, tc.wantErr)
			}
		})
	}
}

// TestDetectKEDA_BoundsAnUnboundedConfig: a config with no timeout (the
// manager's REST timeout is set later) gets DetectTimeout, and the caller's
// config is not changed.
func TestDetectKEDA_BoundsAnUnboundedConfig(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	cfg := &rest.Config{Host: srv.URL}
	if present, err := DetectKEDA(cfg); present || err != nil {
		t.Fatalf("DetectKEDA = %v, %v; want absent, no error", present, err)
	}
	if cfg.Timeout != 0 {
		t.Errorf("the caller's config was changed: Timeout %v", cfg.Timeout)
	}
}
