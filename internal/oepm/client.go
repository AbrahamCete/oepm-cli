package oepm

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/oepm-cli/internal/jsonx"
	"github.com/AbrahamCete/oepm-cli/internal/safe"
)

const (
	defaultHTTPTimeout   = DefaultTimeout
	defaultRetryDelay    = 400 * time.Millisecond
	maxRetryAfterSecs    = 5
	maxRetryAfterDelay   = time.Duration(maxRetryAfterSecs) * time.Second
	maxRetryAfterHintLen = 64
	maxRedirects         = 4
	maxResponseBytes     = 16 << 20 // 16 MiB cap on decompressed response bodies
	maxErrorBodyBytes    = 64 << 10
)

type nonRetryableError struct{ err error }

func (e *nonRetryableError) Error() string { return e.err.Error() }
func (e *nonRetryableError) Unwrap() error { return e.err }

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL overrides the upstream base URL (loopback-only when from OEPM_BASE_URL).
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if canon, err := ValidateLoopbackBaseURL(trimmed); err == nil {
			c.baseURL = canon
			return
		}
		c.baseURL = trimmed
	}
}

// WithHTTPClient injects a custom *http.Client (tests/custom transport).
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRetryDelay overrides the transient retry wait (0 disables sleep in tests).
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithNowFunc overrides the clock for deterministic Retry-After date tests.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func parseLoopbackAddr(host string) (netip.Addr, bool) {
	if host == "" || strings.Contains(host, "%") || strings.Contains(host, "[") || strings.Contains(host, "]") {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if !addr.IsLoopback() {
		return netip.Addr{}, false
	}
	return addr, true
}

func isLoopbackHost(host string) bool {
	if equalFoldASCII(host, "localhost") {
		return true
	}
	_, ok := parseLoopbackAddr(host)
	return ok
}

func canonicalLoopbackHost(host string) string {
	if equalFoldASCII(host, "localhost") {
		return "localhost"
	}
	if addr, ok := parseLoopbackAddr(host); ok {
		return addr.String()
	}
	return strings.ToLower(host)
}

// ValidateLoopbackBaseURL strictly validates OEPM_BASE_URL for local testing only.
// It rejects blank values, non-loopback hosts, lookalikes, userinfo, queries, fragments,
// empty ports, and control/BiDi characters; mixed-case LOCALHOST is accepted and canonicalized.
func ValidateLoopbackBaseURL(raw string) (string, error) {
	if safe.HasInvalidInput(raw) {
		return "", &ValidationError{Message: "OEPM_BASE_URL must be valid UTF-8 without control or BiDi characters"}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not be empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not contain a fragment"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: "OEPM_BASE_URL is not a valid URL"}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &ValidationError{Message: "OEPM_BASE_URL must use http or https"}
	}
	if u.User != nil {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not include credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not include query parameters"}
	}
	if u.Fragment != "" {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not include a fragment"}
	}
	if u.Host == "" {
		return "", &ValidationError{Message: "OEPM_BASE_URL must include a loopback host"}
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not contain an empty port"}
	}
	if strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", &ValidationError{Message: "OEPM_BASE_URL IPv6 addresses must be enclosed in brackets"}
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", &ValidationError{Message: "OEPM_BASE_URL has an invalid port"}
		}
	}
	if !isLoopbackHost(host) {
		return "", &ValidationError{Message: "OEPM_BASE_URL is restricted to loopback hosts (localhost, 127.0.0.1, ::1)"}
	}
	if u.Path != "" && u.Path != "/" {
		return "", &ValidationError{Message: "OEPM_BASE_URL must not include a path"}
	}
	canonHost := canonicalLoopbackHost(host)
	u.Scheme = scheme
	if port != "" {
		u.Host = net.JoinHostPort(canonHost, port)
	} else if strings.Contains(canonHost, ":") {
		u.Host = "[" + canonHost + "]"
	} else {
		u.Host = canonHost
	}
	u.Path = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

// Client is a hardened read-only HTTP client for the OEPM BOPI REST API.
type Client struct {
	baseURL    string
	httpClient *http.Client
	retryDelay time.Duration
	nowFunc    func() time.Time
}

// NewClient constructs a hardened read-only OEPM client.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		nowFunc:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.httpClient == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DisableKeepAlives = true
		if isLoopbackBaseURL(c.baseURL) {
			// Loopback override must never use HTTP(S)_PROXY and only dial loopback addresses.
			tr.Proxy = nil
			tr.DialContext = makeLoopbackDialContext(tr.DialContext)
		}
		c.httpClient = &http.Client{
			Transport:     tr,
			CheckRedirect: makeRedirectChecker(c.baseURL),
		}
	} else {
		cloned := *c.httpClient
		cloned.CheckRedirect = makeRedirectChecker(c.baseURL)
		c.httpClient = &cloned
	}
	return c
}

// Loopback reports whether the client is configured to use a loopback override.
func (c *Client) Loopback() bool { return isLoopbackBaseURL(c.baseURL) }

func makeLoopbackDialContext(baseDial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if baseDial == nil {
		d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		baseDial = d.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback transport refused malformed dial target"}}
		}
		if addrIP, ok := parseLoopbackAddr(host); ok {
			return baseDial(ctx, network, net.JoinHostPort(addrIP.String(), port))
		}
		if !equalFoldASCII(host, "localhost") {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "loopback transport refused non-loopback dial target"}}
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, "localhost")
		if err != nil {
			return nil, err
		}
		var lastErr error
		dialed := false
		for _, ipAddr := range ips {
			parsed, ok := netip.AddrFromSlice(ipAddr.IP)
			if !ok {
				continue
			}
			parsed = parsed.Unmap()
			if !parsed.IsLoopback() {
				continue
			}
			dialed = true
			conn, derr := baseDial(ctx, network, net.JoinHostPort(parsed.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		if !dialed {
			return nil, &nonRetryableError{err: &UpstreamError{Message: "localhost did not resolve to a loopback IP"}}
		}
		return nil, lastErr
	}
}

func canonicalPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if equalFoldASCII(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// makeRedirectChecker enforces strict same-origin parity, rejects credentials/fragments,
// and verifies redirects preserve the escaped API path and canonical query parameters.
func makeRedirectChecker(baseRaw string) func(req *http.Request, via []*http.Request) error {
	baseU, _ := url.Parse(baseRaw)
	loopbackBase := baseU != nil && isLoopbackHost(baseU.Hostname())
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream exceeded redirect limit"}}
		}
		orig := baseU
		if orig == nil && len(via) > 0 {
			orig = via[0].URL
		}
		if orig == nil || req.URL == nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect target could not be verified"}}
		}
		if !equalFoldASCII(orig.Scheme, req.URL.Scheme) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-scheme redirect (blocked)"}}
		}
		if !equalFoldASCII(orig.Hostname(), req.URL.Hostname()) || canonicalPort(orig) != canonicalPort(req.URL) {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream attempted cross-origin redirect (blocked)"}}
		}
		if req.URL.User != nil {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect contained credentials (blocked)"}}
		}
		// 301, 302, and 303 turn a POST into a bodyless GET, which is a different query.
		if len(via) > 0 && via[0].Method != req.Method {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect changed the request method (blocked)"}}
		}
		if req.URL.Fragment != "" {
			return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect contained fragment (blocked)"}}
		}
		if len(via) > 0 && via[0].URL != nil {
			initURL := via[0].URL
			if req.Response != nil && !isRawLocationSafe(req.Response.Header.Get("Location")) {
				return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect contained ambiguous path or query syntax (blocked)"}}
			}
			if !sameApprovedRedirectPath(initURL, req.URL) {
				return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect altered approved API route (blocked)"}}
			}
			if !sameApprovedRedirectQuery(initURL, req.URL) {
				return &nonRetryableError{err: &UpstreamError{Message: "upstream redirect altered approved query parameters (blocked)"}}
			}
		}
		req.URL.Scheme = strings.ToLower(req.URL.Scheme)
		if loopbackBase {
			canonHost := canonicalLoopbackHost(req.URL.Hostname())
			if p := req.URL.Port(); p != "" {
				req.URL.Host = net.JoinHostPort(canonHost, p)
			} else if strings.Contains(canonHost, ":") {
				req.URL.Host = "[" + canonHost + "]"
			} else {
				req.URL.Host = canonHost
			}
		}
		return nil
	}
}

func isRawLocationSafe(rawLoc string) bool {
	if rawLoc == "" || strings.Contains(rawLoc, "#") {
		return false
	}
	pathPart := rawLoc
	queryPart := ""
	if qIdx := strings.IndexByte(rawLoc, '?'); qIdx >= 0 {
		pathPart = rawLoc[:qIdx]
		queryPart = rawLoc[qIdx+1:]
	}
	if strings.HasPrefix(pathPart, "//") {
		rest := pathPart[2:]
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			pathPart = rest[slash:]
		} else {
			pathPart = "/"
		}
	} else if schemeEnd := strings.Index(pathPart, "://"); schemeEnd > 0 {
		rest := pathPart[schemeEnd+3:]
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			pathPart = rest[slash:]
		} else {
			pathPart = "/"
		}
	}
	lowerPath := strings.ToLower(pathPart)
	if strings.Contains(lowerPath, "//") || strings.Contains(lowerPath, "\\") ||
		strings.Contains(lowerPath, "%2f") || strings.Contains(lowerPath, "%5c") || strings.Contains(lowerPath, "%2e") {
		return false
	}
	normPath := pathPart
	if len(normPath) > 1 && strings.HasSuffix(normPath, "/") {
		normPath = normPath[:len(normPath)-1]
	}
	for _, seg := range strings.Split(strings.TrimPrefix(normPath, "/"), "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	if queryPart != "" {
		if strings.Contains(queryPart, ";") {
			return false
		}
		if _, err := url.ParseQuery(queryPart); err != nil {
			return false
		}
	}
	return true
}

func sameApprovedRedirectPath(initURL, targetURL *url.URL) bool {
	rawPath := targetURL.RawPath
	if rawPath == "" {
		rawPath = targetURL.Path
	}
	if rawPath == "" {
		rawPath = "/"
	}
	lowerRaw := strings.ToLower(rawPath)
	if strings.Contains(lowerRaw, "//") || strings.Contains(lowerRaw, "\\") ||
		strings.Contains(lowerRaw, "%2f") || strings.Contains(lowerRaw, "%5c") || strings.Contains(lowerRaw, "%2e") {
		return false
	}
	normTarget := rawPath
	if len(normTarget) > 1 && strings.HasSuffix(normTarget, "/") {
		normTarget = normTarget[:len(normTarget)-1]
	}
	if normTarget != "/" {
		for _, seg := range strings.Split(strings.TrimPrefix(normTarget, "/"), "/") {
			if seg == "" || seg == "." || seg == ".." {
				return false
			}
		}
	}
	initEsc := initURL.EscapedPath()
	if initEsc == "" {
		initEsc = "/"
	}
	if len(initEsc) > 1 && strings.HasSuffix(initEsc, "/") {
		initEsc = initEsc[:len(initEsc)-1]
	}
	return normTarget == initEsc
}

func sameApprovedRedirectQuery(initURL, targetURL *url.URL) bool {
	if targetURL.RawQuery == "" {
		return initURL.RawQuery == "" && !targetURL.ForceQuery && !initURL.ForceQuery
	}
	if strings.Contains(targetURL.RawQuery, ";") {
		return false
	}
	for _, part := range strings.Split(targetURL.RawQuery, "&") {
		if part == "" {
			return false
		}
	}
	reqQ, err := url.ParseQuery(targetURL.RawQuery)
	if err != nil {
		return false
	}
	initQ, err := url.ParseQuery(initURL.RawQuery)
	if err != nil {
		return false
	}
	if len(reqQ) != len(initQ) {
		return false
	}
	for k, iv := range initQ {
		rv, ok := reqQ[k]
		if !ok || len(rv) != len(iv) {
			return false
		}
		ivCopy := append([]string(nil), iv...)
		rvCopy := append([]string(nil), rv...)
		sort.Strings(ivCopy)
		sort.Strings(rvCopy)
		for i := range ivCopy {
			if ivCopy[i] != rvCopy[i] {
				return false
			}
		}
	}
	return true
}

type requestSpec struct {
	method     string
	actionPath string
	query      url.Values
	body       []byte
	actionName string
	// lookup marks routes that address one entity, where HTTP 404 means "not found".
	// Elsewhere a 404 means the route itself is gone, which is an upstream failure.
	lookup bool
}

func (c *Client) doRequest(ctx context.Context, spec requestSpec) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultHTTPTimeout)
		defer cancel()
	}
	endpoint := c.baseURL + spec.actionPath
	if len(spec.query) > 0 {
		endpoint += "?" + spec.query.Encode()
	}

	var wireAttempts atomic.Int32
	tracedCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { wireAttempts.Add(1) },
	})

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if attempt > 0 && wireAttempts.Load() >= 2 {
			return nil, lastErr
		}
		body, retry, wait, err := c.doSingle(tracedCtx, endpoint, spec)
		if err == nil {
			return body, nil
		}
		lastErr = err
		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, nr.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt > 0 || !retry {
			return nil, err
		}
		if wireAttempts.Load() >= 2 {
			return nil, err
		}
		if wait < 0 {
			return nil, err
		}
		if wait == 0 {
			wait = c.retryDelay
		}
		if wait > 0 {
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
				return nil, err
			}
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		}
	}
	return nil, lastErr
}

// doSingle performs one attempt. Only HTTP 503 with an acceptable Retry-After is retryable.
func (c *Client) doSingle(ctx context.Context, endpoint string, spec requestSpec) (body []byte, retry bool, wait time.Duration, err error) {
	var bodyReader io.Reader
	if spec.body != nil {
		bodyReader = bytes.NewReader(spec.body)
	}
	req, err := http.NewRequestWithContext(ctx, spec.method, endpoint, bodyReader)
	if err != nil {
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("failed to build request for %s", spec.actionName)}}
	}
	req.Header.Set("Accept", "application/json, text/plain;q=0.9")
	req.Header.Set("User-Agent", UserAgent)
	if spec.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, -1, ctx.Err()
		}
		var nr *nonRetryableError
		if errors.As(err, &nr) {
			return nil, false, -1, nr
		}
		if isMalformedRedirectError(err) {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("upstream returned malformed redirect target on %s", spec.actionName)}}
		}
		if isPermanentTLSError(err) {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("TLS verification failed fetching %s", spec.actionName)}}
		}
		if isPermanentEncodingError(err) {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("invalid compressed response fetching %s", spec.actionName)}}
		}
		if !isTransientTransportError(err) {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("transport protocol error fetching %s", spec.actionName)}}
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, false, -1, context.DeadlineExceeded
		}
		return nil, false, -1, &UpstreamError{Message: fmt.Sprintf("network error fetching %s", spec.actionName)}
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests:
		raHint, _, _, _ := parseRetryAfterHeaders(resp.Header.Values("Retry-After"), c.nowFunc())
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Blocked:    true,
			RetryAfter: raHint,
			Message:    fmt.Sprintf("OEPM blocked or rate-limited %s (HTTP %d)", spec.actionName, resp.StatusCode),
		}}
	case http.StatusServiceUnavailable:
		raHint, wait, ok, present := parseRetryAfterHeaders(resp.Header.Values("Retry-After"), c.nowFunc())
		if !ok {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{
				StatusCode: resp.StatusCode,
				RetryAfter: raHint,
				Message:    fmt.Sprintf("OEPM service unavailable on %s (HTTP 503)", spec.actionName),
			}}
		}
		if !present {
			wait = 0 // caller replaces 0 with default retryDelay
		}
		return nil, true, wait, &UpstreamError{
			StatusCode: resp.StatusCode,
			RetryAfter: raHint,
			Message:    fmt.Sprintf("OEPM service unavailable on %s (HTTP 503)", spec.actionName),
		}
	case http.StatusNotFound:
		if !spec.lookup {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{
				StatusCode: resp.StatusCode,
				Message:    fmt.Sprintf("OEPM route for %s is unavailable (HTTP 404)", spec.actionName),
			}}
		}
		return nil, false, -1, &nonRetryableError{err: &NotFoundError{Message: fmt.Sprintf("OEPM resource not found for %s (HTTP 404)", spec.actionName)}}
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout:
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("OEPM upstream server error on %s (HTTP %d)", spec.actionName, resp.StatusCode),
		}}
	}
	if resp.StatusCode == http.StatusBadRequest {
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("OEPM rejected request for %s (HTTP 400)", spec.actionName),
		}}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("OEPM returned unexpected HTTP %d on %s", resp.StatusCode, spec.actionName),
		}}
	}

	body, exceeded, err := readBoundedBody(resp.Body, maxResponseBytes, resp.ContentLength)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, -1, ctx.Err()
		}
		if isPermanentEncodingError(err) || isPermanentTLSError(err) || resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("corrupt compressed response body for %s", spec.actionName)}}
		}
		if !isTransientTransportError(err) {
			return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("corrupt or unreadable response body for %s", spec.actionName)}}
		}
		return nil, false, -1, &UpstreamError{Message: fmt.Sprintf("interrupted response reading %s", spec.actionName)}
	}
	if exceeded {
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("OEPM response for %s exceeded %d-byte safety limit", spec.actionName, maxResponseBytes)}}
	}
	if !utf8.Valid(body) {
		return nil, false, -1, &nonRetryableError{err: &UpstreamError{Message: fmt.Sprintf("OEPM response for %s contained invalid UTF-8", spec.actionName)}}
	}
	return body, false, 0, nil
}

func (c *Client) getJSON(ctx context.Context, actionPath string, query url.Values, actionName string) ([]byte, error) {
	return c.fetch(ctx, requestSpec{method: http.MethodGet, actionPath: actionPath, query: query, actionName: actionName})
}

// lookupJSON is getJSON for single-entity routes, where HTTP 404 maps to NotFoundError.
func (c *Client) lookupJSON(ctx context.Context, actionPath string, query url.Values, actionName string) ([]byte, error) {
	return c.fetch(ctx, requestSpec{method: http.MethodGet, actionPath: actionPath, query: query, actionName: actionName, lookup: true})
}

func (c *Client) postReadOnlyJSON(ctx context.Context, actionPath string, query url.Values, payload []byte, actionName string) ([]byte, error) {
	return c.fetch(ctx, requestSpec{method: http.MethodPost, actionPath: actionPath, query: query, body: payload, actionName: actionName})
}

func (c *Client) fetch(ctx context.Context, spec requestSpec) ([]byte, error) {
	body, err := c.doRequest(ctx, spec)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return body, nil
}

func readBoundedBody(r io.Reader, maxBytes int, contentLen int64) ([]byte, bool, error) {
	if contentLen > int64(maxBytes) {
		return nil, true, nil
	}
	initCap := 4096
	if contentLen > int64(initCap) && contentLen <= int64(maxBytes) {
		initCap = int(contentLen)
	}
	buf := make([]byte, 0, initCap)
	var chunk [32 * 1024]byte
	for {
		n, err := r.Read(chunk[:])
		if n > 0 {
			if len(buf)+n > maxBytes {
				return nil, true, nil
			}
			if len(buf)+n > cap(buf) {
				nextCap := cap(buf) * 2
				if nextCap < len(buf)+n {
					nextCap = len(buf) + n
				}
				if nextCap > maxBytes {
					nextCap = maxBytes
				}
				grown := make([]byte, len(buf), nextCap)
				copy(grown, buf)
				buf = grown
			}
			buf = append(buf, chunk[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, false, nil
			}
			return nil, false, err
		}
	}
}

func isMalformedRedirectError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		msg := strings.ToLower(urlErr.Err.Error())
		if strings.Contains(msg, "location") || strings.Contains(msg, "invalid url escape") ||
			strings.Contains(msg, "missing protocol scheme") || strings.Contains(msg, "invalid port") {
			return true
		}
	}
	return false
}

func isPermanentTLSError(err error) bool {
	var (
		unknownAuth x509.UnknownAuthorityError
		certInvalid x509.CertificateInvalidError
		hostErr     x509.HostnameError
		sysRootsErr x509.SystemRootsError
		constrErr   x509.ConstraintViolationError
		recHdrErr   tls.RecordHeaderError
		alertErr    tls.AlertError
		certVerErr  *tls.CertificateVerificationError
	)
	if errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr) ||
		errors.As(err, &sysRootsErr) || errors.As(err, &constrErr) || errors.As(err, &recHdrErr) ||
		errors.As(err, &alertErr) || errors.As(err, &certVerErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http: server gave http response to https client") ||
		strings.Contains(msg, "first record does not look like a tls handshake") ||
		strings.Contains(msg, "remote error: tls:") ||
		strings.Contains(msg, "local error: tls:") ||
		strings.Contains(msg, "tls: ")
}

func isPermanentEncodingError(err error) bool {
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) ||
		errors.Is(err, zlib.ErrHeader) || errors.Is(err, zlib.ErrChecksum) {
		return true
	}
	var corrupt flate.CorruptInputError
	var internal flate.InternalError
	return errors.As(err, &corrupt) || errors.As(err, &internal)
}

func isTransientTransportError(err error) bool {
	if err == nil {
		return false
	}
	if isPermanentTLSError(err) || isPermanentEncodingError(err) || isMalformedRedirectError(err) {
		return false
	}
	var nr *nonRetryableError
	if errors.As(err, &nr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.Temporary() || dnsErr.Timeout()
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) {
		return true
	}
	var temp interface{ Temporary() bool }
	if errors.As(err, &temp) && temp.Temporary() {
		return true
	}
	return false
}

func trimHTTPOWS(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}

func isPrintableASCIIOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseRetryAfterHeaders inspects all Retry-After values per RFC 9110 §10.2.3.
// Absent header retries with the default delay. Present blank, conflicting, malformed,
// int64-overflowing, negative, or >5s values fail closed with zero retries.
func parseRetryAfterHeaders(values []string, now time.Time) (hint string, wait time.Duration, ok bool, present bool) {
	if len(values) == 0 {
		return "", 0, true, false
	}
	normalized := make([]string, 0, len(values))
	var first string
	for i, raw := range values {
		v := trimHTTPOWS(raw)
		if v == "" {
			return "", -1, false, true
		}
		if i == 0 {
			first = v
		} else if v != first {
			return "", -1, false, true
		}
		normalized = append(normalized, v)
	}
	val := normalized[0]
	if len(val) > maxRetryAfterHintLen || !isPrintableASCIIOnly(val) || safe.HasInvalidInput(val) {
		return "", -1, false, true
	}
	if isAllASCIIDigits(val) {
		secs, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			// Overflow or invalid int64: fail closed before any time.Duration conversion.
			return val, -1, false, true
		}
		if secs < 0 || secs > maxRetryAfterSecs {
			return val, -1, false, true
		}
		return val, time.Duration(secs) * time.Second, true, true
	}
	if t, err := http.ParseTime(val); err == nil {
		d := t.Sub(now)
		if d < 0 {
			return val, 0, true, true
		}
		if d > maxRetryAfterDelay {
			return val, -1, false, true
		}
		return val, d, true, true
	}
	return "", -1, false, true
}

// Ensure jsonx is linked for shared validation helpers used by decoders.
var _ = jsonx.TrimWS
