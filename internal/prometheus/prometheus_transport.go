package prometheus

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/prometheus/client_golang/api"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
)

// CreatePrometheusTransport creates a custom transport for the Prometheus client.
// TLS configuration is only applied for https:// endpoints; plain http://
// endpoints (allowed only when PROMETHEUS_ALLOW_HTTP is set, see ValidateTLSConfig)
// use the default transport unmodified.
func CreatePrometheusTransport(cfg *config.Config) (http.RoundTripper, error) {
	// Clone the default transport to get all the good defaults
	transport := http.DefaultTransport.(*http.Transport).Clone()

	if IsHTTPS(cfg.PrometheusBaseURL()) {
		tlsConfig, err := CreateTLSConfig(cfg)
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = tlsConfig
		ctrl.Log.V(logging.VERBOSE).Info("TLS configuration applied to Prometheus HTTPS transport")
	}

	return transport, nil
}

// CreatePrometheusClientConfig creates a complete Prometheus client configuration.
// Supports both direct bearer tokens and token files for flexible authentication.
func CreatePrometheusClientConfig(cfg *config.Config) (*api.Config, error) {
	clientConfig := &api.Config{
		Address: cfg.PrometheusBaseURL(),
	}

	// Create the custom transport; TLS is applied only for https:// endpoints.
	transport, err := CreatePrometheusTransport(cfg)
	if err != nil {
		return nil, err
	}

	// Add bearer token authentication if provided
	bearerToken := cfg.PrometheusBearerToken()

	// If no direct bearer token but token path is provided, read from file
	if bearerToken == "" && cfg.PrometheusTokenPath() != "" {
		tokenBytes, err := os.ReadFile(cfg.PrometheusTokenPath())
		if err != nil {
			return nil, fmt.Errorf("failed to read bearer token from %s: %w", cfg.PrometheusTokenPath(), err)
		}
		bearerToken = strings.TrimSpace(string(tokenBytes))
		ctrl.Log.V(logging.VERBOSE).Info("Bearer token loaded from file", "path", cfg.PrometheusTokenPath())
	}

	if bearerToken != "" {
		// Create a custom round tripper that adds the bearer token
		transport = &bearerTokenRoundTripper{
			base:  transport,
			token: bearerToken,
		}
	}

	if ns := cfg.PrometheusQueryNamespace(); ns != "" {
		transport = &namespaceRoundTripper{base: transport, namespace: ns}
		ctrl.Log.Info("Prometheus queries scoped to a namespace", "namespace", ns)
	}

	clientConfig.RoundTripper = transport

	return clientConfig, nil
}

// namespaceRoundTripper adds namespace=<namespace> to every request
// (PROMETHEUS_QUERY_NAMESPACE): a tenancy endpoint answers only queries
// that name the namespace, and enforces it on every selector. The parameter
// goes on the URL, and on a form-encoded POST body as well, since the
// client sends queries as POST forms first: a proxy that reads either finds
// it. A parameter already set is replaced, so a query cannot name another
// namespace.
type namespaceRoundTripper struct {
	base      http.RoundTripper
	namespace string
}

// RoundTrip sets the namespace parameter, then sends the request.
func (n *namespaceRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	q := out.URL.Query()
	q.Set("namespace", n.namespace)
	out.URL.RawQuery = q.Encode()
	if req.Method == http.MethodPost && req.Body != nil &&
		strings.HasPrefix(req.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("reading the query form: %w", err)
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, fmt.Errorf("parsing the query form: %w", err)
		}
		form.Set("namespace", n.namespace)
		enc := form.Encode()
		out.Body = io.NopCloser(strings.NewReader(enc))
		out.ContentLength = int64(len(enc))
		out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(enc)), nil }
	}
	return n.base.RoundTrip(out)
}

// bearerTokenRoundTripper adds bearer token authentication to HTTPS requests.
// The header is only set for https:// requests to prevent credential leakage
// if a redirect leads to a plain http:// endpoint.
type bearerTokenRoundTripper struct {
	base  http.RoundTripper
	token string
}

// RoundTrip adds the Authorization header for HTTPS requests only.
func (b *bearerTokenRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == schemeHTTPS {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(req)
}
