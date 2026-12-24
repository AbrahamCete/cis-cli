package cis

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/cis-cli/internal/safe"
)

const (
	apiPrefix             = "/o/opendata/v1.0"
	requestTimeout        = 45 * time.Second
	responseHeaderTimeout = 20 * time.Second
	defaultRetryDelay     = 500 * time.Millisecond
	maxBodyBytes          = 16 << 20 // 16 MiB HTTP response body cap
	maxTaxonomyBytes      = 4 << 20  // the largest real vocabulary takes under 1 MiB
	maxRedirects          = 3
	maxRetryAfterSecs     = 5
	maxRetryAfterDelay    = maxRetryAfterSecs * time.Second
	userAgent             = "cis-cli/0.1 (+https://github.com/AbrahamCete/cis-cli)"
)

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithBaseURL overrides the upstream origin. Loopback origins disable proxies and
// enforce a loopback-only DialContext.
func WithBaseURL(raw string) ClientOption {
	return func(c *Client) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if canonical, err := ValidateLoopbackBaseURL(trimmed); err == nil {
			c.baseURL = canonical
			c.loopbackOnly = true
			return
		}
		c.baseURL = trimmed
	}
}

// WithHTTPClient injects a custom *http.Client (primarily for unit tests).
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRetryDelay overrides the 503 retry delay (0 disables sleep in tests).
func WithRetryDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithNowFunc overrides the clock for deterministic Retry-After and retrieved_at tests.
func WithNowFunc(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

// WithSleepFunc overrides context-aware sleeping for deterministic retry tests.
func WithSleepFunc(fn func(context.Context, time.Duration) error) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.sleepFunc = fn
		}
	}
}

func defaultSleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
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

func isAllowedLoopbackHost(host string) bool {
	if equalFoldASCII(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	if addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	return addr == netip.MustParseAddr("127.0.0.1") || addr == netip.MustParseAddr("::1")
}

// ValidateLoopbackBaseURL strictly validates and canonicalizes a CIS_BASE_URL
// override for local testing only. Allows ONLY ASCII localhost, 127.0.0.1, or [::1], with
// http or https scheme, optional port, and no path (other than optional "/"), userinfo,
// query, fragment, or IPv6 zone ID. Canonicalizes scheme and host to lowercase.
func ValidateLoopbackBaseURL(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", &ValidationError{Message: "CIS_BASE_URL must be valid UTF-8"}
	}
	if safe.HasControlChars(raw) {
		return "", &ValidationError{Message: "CIS_BASE_URL must not contain control characters"}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: "CIS_BASE_URL must not be empty"}
	}
	if strings.Contains(trimmed, "#") {
		return "", &ValidationError{Message: "CIS_BASE_URL must not contain a fragment"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: "CIS_BASE_URL is not a valid URL"}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &ValidationError{Message: "CIS_BASE_URL must use http or https"}
	}
	if u.User != nil {
		return "", &ValidationError{Message: "CIS_BASE_URL must not include credentials"}
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", &ValidationError{Message: "CIS_BASE_URL must not include query parameters"}
	}
	if u.Fragment != "" {
		return "", &ValidationError{Message: "CIS_BASE_URL must not include a fragment"}
	}
	if u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return "", &ValidationError{Message: "CIS_BASE_URL must be an origin without a path"}
	}
	if u.Host == "" {
		return "", &ValidationError{Message: "CIS_BASE_URL must include a loopback host"}
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: "CIS_BASE_URL must not contain an empty port"}
	}
	if strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", &ValidationError{Message: "CIS_BASE_URL IPv6 addresses must be enclosed in brackets"}
	}
	host := u.Hostname()
	port := u.Port()
	if port != "" {
		p, err := ParseStrictInt(port)
		if err != nil || p < 1 || p > 65535 {
			return "", &ValidationError{Message: "CIS_BASE_URL has an invalid port"}
		}
	}
	if !isAllowedLoopbackHost(host) {
		return "", &ValidationError{Message: "CIS_BASE_URL is restricted to loopback hosts (localhost, 127.0.0.1, ::1)"}
	}
	u.Scheme = scheme
	u.Path = ""
	u.RawPath = ""
	canonHost := strings.ToLower(host)
	if port != "" {
		u.Host = net.JoinHostPort(canonHost, port)
	} else if strings.Contains(canonHost, ":") {
		u.Host = "[" + canonHost + "]"
	} else {
		u.Host = canonHost
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Client is a strictly read-only HTTP client for the CIS open data catalogue.
type Client struct {
	baseURL      string
	loopbackOnly bool
	httpClient   *http.Client
	retryDelay   time.Duration
	nowFunc      func() time.Time
	sleepFunc    func(context.Context, time.Duration) error
}

// IsLoopbackOverride reports whether this client is targeting a local loopback override.
func (c *Client) IsLoopbackOverride() bool {
	return c != nil && c.loopbackOnly
}

func hardenTransport(tr *http.Transport, loopbackOnly bool) *http.Transport {
	trCopy := tr.Clone()
	trCopy.DisableKeepAlives = true
	if trCopy.ResponseHeaderTimeout == 0 {
		trCopy.ResponseHeaderTimeout = responseHeaderTimeout
	}
	if loopbackOnly {
		trCopy.Proxy = nil
		trCopy.DialContext = makeLoopbackDialContext()
	}
	return trCopy
}

// NewClient constructs a hardened read-only CIS client.
func NewClient(opts ...ClientOption) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		nowFunc:    time.Now,
		sleepFunc:  defaultSleepCtx,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	checkRedirect := makeRedirectChecker(c.baseURL)

	if c.httpClient == nil {
		tr := hardenTransport(http.DefaultTransport.(*http.Transport), c.loopbackOnly)
		c.httpClient = &http.Client{
			Transport:     tr,
			CheckRedirect: checkRedirect,
		}
	} else {
		cloned := *c.httpClient
		cloned.CheckRedirect = checkRedirect
		switch tr := cloned.Transport.(type) {
		case nil:
			cloned.Transport = hardenTransport(http.DefaultTransport.(*http.Transport), c.loopbackOnly)
		case *http.Transport:
			cloned.Transport = hardenTransport(tr, c.loopbackOnly)
		}
		c.httpClient = &cloned
	}
	return c
}

func makeLoopbackDialContext() func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, &UpstreamError{Message: "loopback override blocked invalid dial address"}
		}
		if !isAllowedLoopbackHost(host) {
			return nil, &UpstreamError{Message: "loopback override blocked non-loopback dial target"}
		}
		if parsed, err := netip.ParseAddr(host); err == nil {
			if !parsed.IsLoopback() || parsed.Zone() != "" || parsed.Is4In6() {
				return nil, &UpstreamError{Message: "loopback override blocked non-loopback IP"}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(parsed.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, &UpstreamError{Message: "failed to resolve loopback host"}
		}
		var firstErr error
		for _, ipAddr := range ips {
			parsed, ok := netip.AddrFromSlice(ipAddr.IP)
			if !ok {
				return nil, &UpstreamError{Message: "loopback host resolved to invalid IP"}
			}
			parsed = parsed.Unmap()
			if !parsed.IsLoopback() {
				return nil, &UpstreamError{Message: "loopback host resolved to non-loopback IP (blocked)"}
			}
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(parsed.String(), port))
			if derr == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = derr
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, &UpstreamError{Message: "no loopback address available"}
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

// makeRedirectChecker allows only redirects that repeat the original request: same origin,
// method, escaped path, and canonical query. A 301, 302, or 303 answer to a POST is always
// blocked, because following it would silently turn the search into a GET.
func makeRedirectChecker(baseRaw string) func(req *http.Request, via []*http.Request) error {
	base, baseErr := url.Parse(baseRaw)
	return func(req *http.Request, via []*http.Request) error {
		blocked := func(reason string) error {
			return &UpstreamError{Blocked: true, Message: "upstream redirect blocked: " + reason}
		}
		if baseErr != nil || len(via) == 0 {
			return blocked("the target could not be verified")
		}
		orig, target := via[0], req.URL
		switch {
		case len(via) > maxRedirects:
			return blocked("too many redirects")
		case req.Method != orig.Method:
			return blocked("it changes the request method")
		case !equalFoldASCII(base.Scheme, target.Scheme) || !equalFoldASCII(base.Hostname(), target.Hostname()) ||
			canonicalPort(base) != canonicalPort(target):
			return blocked("it leaves the CIS origin")
		case target.User != nil || target.Fragment != "":
			return blocked("it carries credentials or a fragment")
		case target.EscapedPath() != orig.URL.EscapedPath():
			return blocked("it changes the path")
		}
		origQuery, err1 := url.ParseQuery(orig.URL.RawQuery)
		targetQuery, err2 := url.ParseQuery(target.RawQuery)
		if err1 != nil || err2 != nil || origQuery.Encode() != targetQuery.Encode() {
			return blocked("it changes the query")
		}
		return nil
	}
}

// parseRetryAfterStrictly parses HTTP Retry-After headers conservatively.
// Returns (delay, retryable, sanitizedHeader).
// Absent header -> (fallbackDelay, true, "").
// Multiple conflicting/blank/unparseable/negative/>5s headers -> fail closed (retryable=false).
func parseRetryAfterStrictly(headers []string, now time.Time, fallback time.Duration) (time.Duration, bool, string) {
	if len(headers) == 0 {
		return fallback, true, ""
	}
	if len(headers) > 1 {
		return 0, false, safe.Redact(strings.Join(headers, ", "))
	}
	raw := trimASCIIOWS(headers[0])
	if raw == "" || safe.HasControlChars(raw) {
		return 0, false, safe.Redact(headers[0])
	}
	if secs, err := ParseStrictInt(raw); err == nil {
		// Reject before converting to time.Duration: secs * time.Second can overflow int64
		// and wrap to a small or negative duration that would fail open.
		if secs > maxRetryAfterSecs {
			return 0, false, raw
		}
		return time.Duration(secs) * time.Second, true, raw
	}
	if ts, err := http.ParseTime(raw); err == nil {
		d := ts.Sub(now)
		if d < 0 {
			d = 0
		}
		if d > maxRetryAfterDelay {
			return 0, false, raw
		}
		return d, true, raw
	}
	return 0, false, safe.Redact(raw)
}

func trimASCIIOWS(s string) string {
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

func isTLSError(err error) bool {
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	var sysRoots x509.SystemRootsError
	var recordHdr tls.RecordHeaderError
	var alert tls.AlertError
	var opErr *net.OpError
	// crypto/tls reports fatal alerts as net.OpError with these operations.
	if errors.As(err, &opErr) && (opErr.Op == "remote error" || opErr.Op == "local error") {
		return true
	}
	return errors.As(err, &alert) || errors.As(err, &unknownAuth) ||
		errors.As(err, &hostErr) ||
		errors.As(err, &certInvalid) ||
		errors.As(err, &sysRoots) ||
		errors.As(err, &recordHdr)
}

func isDecompressionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) {
		return true
	}
	var corrupt flate.CorruptInputError
	if errors.As(err, &corrupt) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "gzip") || strings.Contains(msg, "flate")
}

var errBodyTooLarge = errors.New("response body exceeds limit")

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	lr := io.LimitReader(r, limit+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errBodyTooLarge
	}
	return data, nil
}

// isNotFoundBody recognizes the body CIS sends for an unknown code. For an unknown endpoint it
// sends the same status plus a title. Any other 404 comes from an intermediary.
func isNotFoundBody(body []byte) bool {
	var v struct {
		Status string `json:"status"`
		Title  string `json:"title"`
	}
	return decodeStrict(body, &v) == nil && v.Status == "NOT_FOUND" && v.Title == ""
}

// badRequestReason extracts the explanation CIS gives with HTTP 400.
func badRequestReason(body []byte) string {
	var v struct {
		Error string `json:"error"`
		Title string `json:"title"`
	}
	if decodeStrict(body, &v) != nil || v.Error+v.Title == "" {
		return ""
	}
	return ": " + safe.Truncate(safe.Redact(strings.TrimSpace(v.Error+v.Title)), 200)
}

// request performs one read-only call. Only HTTP 503 is retried, once, and only when
// Retry-After is absent or at most 5 seconds. A response over limit bytes is an error.
func (c *Client) request(ctx context.Context, method, path string, body []byte, label string, limit int64) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		status, header, data, err := c.send(ctx, method, path, body, label, limit)
		if err != nil {
			return nil, err
		}
		fail := &UpstreamError{StatusCode: status, Message: fmt.Sprintf("CIS returned HTTP %d for %s", status, label)}
		switch status {
		case http.StatusOK:
			return data, nil
		case http.StatusBadRequest:
			fail.Message += badRequestReason(data)
		case http.StatusForbidden, http.StatusTooManyRequests:
			fail.Blocked = true
			fail.RetryAfter = safe.Redact(strings.Join(header.Values("Retry-After"), ", "))
			fail.Message = fmt.Sprintf("CIS rejected the request for %s with HTTP %d", label, status)
			if status == http.StatusTooManyRequests {
				fail.Message += " (documented limit: 60 requests per minute)"
			}
		case http.StatusNotFound:
			fail.recordMissing = isNotFoundBody(data)
		case http.StatusServiceUnavailable:
			delay, retry, retryAfter := parseRetryAfterStrictly(header.Values("Retry-After"), c.nowFunc(), c.retryDelay)
			if attempt == 0 && retry {
				if err := c.sleepFunc(ctx, delay); err != nil {
					return nil, err
				}
				continue
			}
			fail.RetryAfter = retryAfter
		}
		return nil, fail
	}
}

// send issues one HTTP request and reads the bounded body.
func (c *Client) send(ctx context.Context, method, path string, body []byte, label string, limit int64) (int, http.Header, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+apiPrefix+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, &UpstreamError{Message: "failed to build the request for " + label}
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "es-ES")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, describeFailure(ctx, err, label)
	}
	defer resp.Body.Close()
	data, err := readBoundedBody(resp.Body, limit)
	if errors.Is(err, errBodyTooLarge) && resp.StatusCode == http.StatusOK {
		return 0, nil, nil, &UpstreamError{Message: fmt.Sprintf("the response for %s exceeded the %d-byte cap", label, limit)}
	}
	if err != nil && resp.StatusCode == http.StatusOK {
		return 0, nil, nil, describeFailure(ctx, err, label)
	}
	return resp.StatusCode, resp.Header, data, nil
}

func describeFailure(ctx context.Context, err error, label string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue
	}
	kind := "network error"
	switch {
	case isTLSError(err):
		kind = "TLS connection failed"
	case isDecompressionError(err):
		kind = "decompression error"
	}
	return &UpstreamError{Message: fmt.Sprintf("%s for %s: %s", kind, label, safe.Redact(err.Error()))}
}

func badShape(label string, err error) error {
	return &UpstreamError{Message: fmt.Sprintf("unexpected response for %s: %s", label, safe.Redact(err.Error()))}
}

func (c *Client) meta(notes noteSet) Meta {
	return Meta{
		Notes:            notes,
		Source:           DefaultSource(),
		RetrievedAt:      c.nowFunc().UTC().Format(time.RFC3339),
		LoopbackOverride: c.loopbackOnly,
	}
}

// search runs a planned search and returns the rows that belong to the requested page.
func (c *Client) search(ctx context.Context, resource string, p *searchPlan, rowsOf func(*rawPage) []json.RawMessage) ([]json.RawMessage, Paging, noteSet, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	label := resource + " search"
	body, err := json.Marshal(p.body)
	if err != nil {
		return nil, Paging{}, nil, badShape(label, err)
	}
	data, err := c.request(ctx, http.MethodPost, "/"+resource+"/search", body, label, maxBodyBytes)
	if err != nil {
		var ue *UpstreamError
		if errors.As(err, &ue) && ue.StatusCode == http.StatusForbidden && strings.ContainsAny(p.criteria.Query, "()") {
			ue.Message += "; the CIS firewall may have rejected the parentheses in the query: write (a OR b) AND c as +(a b) +c"
		}
		return nil, Paging{}, nil, err
	}
	var raw rawPage
	if err := decodeStrict(data, &raw); err != nil {
		return nil, Paging{}, nil, badShape(label, err)
	}
	rows := rowsOf(&raw)
	if rows == nil {
		return nil, Paging{}, nil, badShape(label, errors.New("missing "+resource+" list"))
	}
	notes := noteSet(p.notes)
	pg, keep, err := paging(p, &raw, len(rows), &notes)
	if err != nil {
		return nil, Paging{}, nil, badShape(label, err)
	}
	return rows[:keep], pg, notes, nil
}

// normalizer is implemented by the raw record types.
type normalizer[T any] interface {
	normalize(*noteSet) (T, error)
}

// decodeRows converts raw rows. Without a query the relevance score is a meaningless
// constant, so the searches drop it.
func decodeRows[T any, R any, P interface {
	*R
	normalizer[T]
}](rows []json.RawMessage, label string, notes *noteSet) ([]T, error) {
	out := make([]T, 0, len(rows))
	for _, row := range rows {
		var raw R
		if err := json.Unmarshal(row, &raw); err != nil {
			return nil, badShape(label, err)
		}
		v, err := P(&raw).normalize(notes)
		if err != nil {
			return nil, badShape(label, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// SearchSurveys searches CIS studies.
func (c *Client) SearchSurveys(ctx context.Context, o SearchOptions) (*SurveysResult, error) {
	if o.Survey != "" {
		return nil, invalid("survey applies only to question searches")
	}
	p, err := planSearch(o, surveySortFields, "datePublished:desc")
	if err != nil {
		return nil, err
	}
	if p.filtersByDate() {
		p.notes = append(p.notes, noteUndatedExcluded)
	}
	rows, pg, notes, err := c.search(ctx, "surveys", p, func(r *rawPage) []json.RawMessage { return r.Surveys })
	if err != nil {
		return nil, err
	}
	list, err := decodeRows[Survey, rawSurvey](rows, "surveys search", &notes)
	if err != nil {
		return nil, err
	}
	if p.criteria.Query == "" {
		for i := range list {
			list[i].Score = nil
		}
	}
	return &SurveysResult{Criteria: p.criteria, Paging: pg, Surveys: list, Meta: c.meta(notes)}, nil
}

// SearchQuestions searches survey questions. On this endpoint the upstream field datePublished
// holds the date the study's record was created (dateBdeCreated), not its publication date.
func (c *Client) SearchQuestions(ctx context.Context, o SearchOptions) (*QuestionsResult, error) {
	order := "datePublished:desc"
	if o.Survey != "" {
		order = "code:asc"
	}
	p, err := planSearch(o, questionSortFields, order)
	if err != nil {
		return nil, err
	}
	if p.filtersByDate() || strings.HasPrefix(p.body.Sort, "datePublished:") {
		p.notes = append(p.notes, noteQuestionDates)
	}
	rows, pg, notes, err := c.search(ctx, "questions", p, func(r *rawPage) []json.RawMessage { return r.Questions })
	if err != nil {
		return nil, err
	}
	list, err := decodeRows[Question, rawQuestion](rows, "questions search", &notes)
	if err != nil {
		return nil, err
	}
	if p.criteria.Query == "" {
		for i := range list {
			list[i].Score = nil
		}
	}
	return &QuestionsResult{Criteria: p.criteria, Paging: pg, Questions: list, Meta: c.meta(notes)}, nil
}

// SearchSeries searches CIS time series. The API cannot filter series by date.
func (c *Client) SearchSeries(ctx context.Context, o SearchOptions) (*SeriesResult, error) {
	if o.Survey != "" || o.Since != "" || o.Until != "" {
		return nil, invalid("series can only be filtered by query and category")
	}
	p, err := planSearch(o, seriesSortFields, "code:asc")
	if err != nil {
		return nil, err
	}
	rows, pg, notes, err := c.search(ctx, "series", p, func(r *rawPage) []json.RawMessage { return r.Series })
	if err != nil {
		return nil, err
	}
	list, err := decodeRows[Series, rawSeries](rows, "series search", &notes)
	if err != nil {
		return nil, err
	}
	if p.criteria.Query == "" {
		for i := range list {
			list[i].Score = nil
		}
	}
	return &SeriesResult{Criteria: p.criteria, Paging: pg, Series: list, Meta: c.meta(notes)}, nil
}

// getRecord fetches one record by code. Only the API's own NOT_FOUND answer means that the
// code is unknown.
func (c *Client) getRecord(ctx context.Context, kind, path string, code string, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	label := kind + " " + code
	data, err := c.request(ctx, http.MethodGet, path, nil, label, maxBodyBytes)
	if err != nil {
		var ue *UpstreamError
		if errors.As(err, &ue) && ue.recordMissing {
			return &NotFoundError{Message: fmt.Sprintf("CIS has no %s with code %s", kind, code)}
		}
		return err
	}
	if err := decodeStrict(data, dst); err != nil {
		return badShape(label, err)
	}
	return nil
}

// checkCode rejects an answer about another record. CIS matches codes case-insensitively.
func checkCode(kind, want, got string) error {
	if !strings.EqualFold(want, got) {
		return badShape(kind+" "+want, errors.New("the response is for another record"))
	}
	return nil
}

// GetSurvey fetches one study with its attached documents and related series.
func (c *Client) GetSurvey(ctx context.Context, code string) (*SurveyResult, error) {
	code, err := ValidateSurveyCode(code)
	if err != nil {
		return nil, err
	}
	var raw rawSurvey
	if err := c.getRecord(ctx, "survey", "/surveys/"+url.PathEscape(code)+"?nestedFields=documents,series", code, &raw); err != nil {
		return nil, err
	}
	var notes noteSet
	s, err := raw.normalize(&notes)
	if err != nil {
		return nil, badShape("survey "+code, err)
	}
	if err := checkCode("survey", code, s.Code); err != nil {
		return nil, err
	}
	return &SurveyResult{Survey: s, Meta: c.meta(notes)}, nil
}

// GetQuestion fetches one question with its parent study.
func (c *Client) GetQuestion(ctx context.Context, code string) (*QuestionResult, error) {
	code, err := ValidateQuestionCode(code)
	if err != nil {
		return nil, err
	}
	var raw rawQuestion
	if err := c.getRecord(ctx, "question", "/questions/"+url.PathEscape(code)+"?nestedFields=survey", code, &raw); err != nil {
		return nil, err
	}
	var notes noteSet
	q, err := raw.normalize(&notes)
	if err != nil {
		return nil, badShape("question "+code, err)
	}
	if err := checkCode("question", code, q.Code); err != nil {
		return nil, err
	}
	return &QuestionResult{Question: q, Meta: c.meta(notes)}, nil
}

// GetSeries fetches one time series.
func (c *Client) GetSeries(ctx context.Context, code string) (*SeriesDetailResult, error) {
	code, err := ValidateSeriesCode(code)
	if err != nil {
		return nil, err
	}
	var raw rawSeries
	if err := c.getRecord(ctx, "series", "/series/"+url.PathEscape(code), code, &raw); err != nil {
		return nil, err
	}
	var notes noteSet
	s, err := raw.normalize(&notes)
	if err != nil {
		return nil, badShape("series "+code, err)
	}
	if err := checkCode("series", code, s.Code); err != nil {
		return nil, err
	}
	return &SeriesDetailResult{Series: s, Meta: c.meta(notes)}, nil
}

// Taxonomies lists the vocabularies, or the categories of one vocabulary. contains keeps only
// the categories whose name includes that text, ignoring case and accents.
func (c *Client) Taxonomies(ctx context.Context, vocabulary, contains string) (*TaxonomiesResult, error) {
	var err error
	path, label := "/taxonomies", "taxonomies"
	if vocabulary != "" {
		if vocabulary, err = ValidateVocabulary(vocabulary); err != nil {
			return nil, err
		}
		path += "/" + url.PathEscape(vocabulary)
		label += " " + vocabulary
	}
	if contains != "" {
		if vocabulary == "" {
			return nil, invalid("contains requires a vocabulary")
		}
		if contains, err = validateText("contains", contains); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	data, err := c.request(ctx, http.MethodGet, path, nil, label, maxTaxonomyBytes)
	if err != nil {
		return nil, err
	}
	res := &TaxonomiesResult{Contains: contains, Meta: c.meta(nil)}

	if vocabulary == "" {
		var raw rawVocabularies
		if err := decodeTaxonomy(data, &raw); err != nil {
			return nil, badShape(label, err)
		}
		if len(raw.Vocabularies) == 0 {
			return nil, badShape(label, errors.New("missing vocabularies"))
		}
		if len(raw.Vocabularies) > maxCategories {
			return nil, badShape(label, fmt.Errorf("more than %d vocabularies", maxCategories))
		}
		for _, v := range raw.Vocabularies {
			res.Vocabularies = append(res.Vocabularies, Vocabulary{Code: strings.TrimSpace(v.Code), Name: line(v.Name)})
		}
		res.TotalCount, res.Returned = len(res.Vocabularies), len(res.Vocabularies)
		return res, nil
	}

	var raw rawCategory
	if err := decodeTaxonomy(data, &raw); err != nil {
		return nil, badShape(label, err)
	}
	if raw.Code != vocabulary {
		return nil, badShape(label, errors.New("the response is for another vocabulary"))
	}
	all, err := flatten(nil, raw.Categories, "", 1)
	if err != nil {
		return nil, badShape(label, err)
	}
	res.Vocabulary = &Vocabulary{Code: vocabulary, Name: line(raw.Name)}
	res.Categories = make([]Category, 0, len(all))
	want := foldText(contains)
	for _, cat := range all {
		if strings.Contains(foldText(cat.Name), want) {
			res.Categories = append(res.Categories, cat)
		}
	}
	res.TotalCount, res.Returned = len(all), len(res.Categories)
	return res, nil
}
