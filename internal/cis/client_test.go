package cis

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const emptySurveys = `{"totalCount":0,"page":1,"surveys":[]}`

var firstPage = SearchOptions{Page: 1, PageSize: 20}

func fixedNow() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }

// newTestClient returns a client for a loopback server and a counter of requests.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return NewClient(WithBaseURL(srv.URL), WithRetryDelay(0), WithNowFunc(fixedNow)), &hits
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestValidateLoopbackBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "localhost http", in: "http://localhost:8080", want: "http://localhost:8080"},
		{name: "mixed case LOCALHOST", in: "HTTP://LOCALHOST:8080/", want: "http://localhost:8080"},
		{name: "ipv4 loopback", in: "http://127.0.0.1:9000", want: "http://127.0.0.1:9000"},
		{name: "ipv6 loopback", in: "http://[::1]:9000", want: "http://[::1]:9000"},
		{name: "https localhost", in: "https://localhost", want: "https://localhost"},
		{name: "blank", in: "   ", wantErr: true},
		{name: "non loopback host", in: "https://www.cis.es", wantErr: true},
		{name: "localhost subdomain", in: "http://foo.localhost", wantErr: true},
		{name: "userinfo", in: "http://user:pass@localhost:8080", wantErr: true},
		{name: "path", in: "http://localhost:8080/o", wantErr: true},
		{name: "query", in: "http://localhost:8080?x=1", wantErr: true},
		{name: "fragment", in: "http://localhost:8080#frag", wantErr: true},
		{name: "bad scheme ftp", in: "ftp://localhost", wantErr: true},
		{name: "empty port", in: "http://localhost:", wantErr: true},
		{name: "port out of range", in: "http://localhost:70000", wantErr: true},
		{name: "port zero", in: "http://localhost:0", wantErr: true},
		{name: "ipv6 zone", in: "http://[::1%25lo]:80", wantErr: true},
		{name: "control chars", in: "http://localhost/\x07", wantErr: true},
		{name: "other ip", in: "http://10.0.0.1:80", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateLoopbackBaseURL(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tt.in, got)
				}
				var ve *ValidationError
				if !errors.As(err, &ve) {
					t.Fatalf("expected ValidationError, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("canonical %q = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseRetryAfterStrictly(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	fallback := 500 * time.Millisecond

	cases := []struct {
		name       string
		headers    []string
		wantDelay  time.Duration
		wantRetry  bool
		wantHeader string
	}{
		{name: "absent", headers: nil, wantDelay: fallback, wantRetry: true},
		{name: "zero", headers: []string{"0"}, wantDelay: 0, wantRetry: true, wantHeader: "0"},
		{name: "five", headers: []string{"5"}, wantDelay: 5 * time.Second, wantRetry: true, wantHeader: "5"},
		{name: "more than five", headers: []string{"6"}, wantRetry: false, wantHeader: "6"},
		{name: "overflowing int64 before duration conversion", headers: []string{"999999999999999999999999"}, wantRetry: false},
		{name: "max int64 seconds", headers: []string{"9223372036854775807"}, wantRetry: false},
		{name: "blank", headers: []string{"   "}, wantRetry: false},
		{name: "control", headers: []string{"1\u202e"}, wantRetry: false},
		{name: "negative", headers: []string{"-1"}, wantRetry: false},
		{name: "garbage", headers: []string{"soon"}, wantRetry: false},
		{name: "conflicting duplicates", headers: []string{"1", "2"}, wantRetry: false},
		{name: "http date future within bound", headers: []string{now.Add(3 * time.Second).Format(http.TimeFormat)}, wantDelay: 3 * time.Second, wantRetry: true},
		{name: "http date future beyond bound", headers: []string{now.Add(10 * time.Second).Format(http.TimeFormat)}, wantRetry: false},
		{name: "http date past", headers: []string{now.Add(-10 * time.Second).Format(http.TimeFormat)}, wantDelay: 0, wantRetry: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			delay, retry, header := parseRetryAfterStrictly(tt.headers, now, fallback)
			if retry != tt.wantRetry {
				t.Fatalf("retry = %v, want %v (header=%q)", retry, tt.wantRetry, header)
			}
			if retry && delay != tt.wantDelay {
				t.Fatalf("delay = %v, want %v", delay, tt.wantDelay)
			}
			if tt.wantHeader != "" && header != tt.wantHeader {
				t.Fatalf("header = %q, want %q", header, tt.wantHeader)
			}
		})
	}
}

func TestStatusHandlingNeverRetriesExcept503(t *testing.T) {
	tests := []struct {
		status  int
		blocked bool
	}{
		{http.StatusBadRequest, false},
		{http.StatusForbidden, true},
		{http.StatusNotFound, false},
		{http.StatusTooManyRequests, true},
		{http.StatusInternalServerError, false},
		{http.StatusBadGateway, false},
		{http.StatusGatewayTimeout, false},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			c, hits := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(tt.status)
			})
			_, err := c.SearchSurveys(context.Background(), firstPage)
			var ue *UpstreamError
			if !errors.As(err, &ue) || ue.StatusCode != tt.status || ue.Blocked != tt.blocked {
				t.Fatalf("err = %#v", err)
			}
			if tt.status == http.StatusTooManyRequests && ue.RetryAfter != "1" {
				t.Errorf("Retry-After = %q, want it surfaced", ue.RetryAfter)
			}
			if hits.Load() != 1 {
				t.Errorf("%d requests, want 1", hits.Load())
			}
		})
	}
}

func Test503RetryPolicy(t *testing.T) {
	tests := []struct {
		name       string
		retryAfter []string
		wantHits   int32
		wantSleep  time.Duration
	}{
		{"absent header", nil, 2, 0},
		{"within bound", []string{"2"}, 2, 2 * time.Second},
		{"over bound", []string{"6"}, 1, 0},
		{"blank", []string{""}, 1, 0},
		{"conflicting", []string{"1", "2"}, 1, 0},
		{"wraps int64 nanoseconds", []string{"18446744074"}, 1, 0},
		{"exceeds int64", []string{"99999999999999999999"}, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, hits := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				for _, v := range tt.retryAfter {
					w.Header().Add("Retry-After", v)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			var slept time.Duration
			c.sleepFunc = func(_ context.Context, d time.Duration) error { slept += d; return nil }
			_, err := c.SearchSurveys(context.Background(), firstPage)
			var ue *UpstreamError
			if !errors.As(err, &ue) || ue.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("err = %v", err)
			}
			if hits.Load() != tt.wantHits || slept != tt.wantSleep {
				t.Errorf("requests = %d, slept = %v; want %d, %v", hits.Load(), slept, tt.wantHits, tt.wantSleep)
			}
		})
	}

	t.Run("second attempt succeeds with the same body", func(t *testing.T) {
		var bodies []string
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			if len(bodies) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, emptySurveys)
		})
		if _, err := c.SearchSurveys(context.Background(), firstPage); err != nil {
			t.Fatal(err)
		}
		if len(bodies) != 2 || bodies[0] == "" || bodies[0] != bodies[1] {
			t.Errorf("bodies = %q", bodies)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestTransportFailuresAreNotRetried(t *testing.T) {
	body := func(r io.Reader) func(*http.Request) (*http.Response, error) {
		return func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(r), Request: req}, nil
		}
	}
	fail := func(err error) func(*http.Request) (*http.Response, error) {
		return func(*http.Request) (*http.Response, error) { return nil, err }
	}
	tests := []struct {
		name string
		rt   roundTripFunc
		want string
	}{
		{"untrusted certificate", fail(x509.UnknownAuthorityError{}), "TLS connection failed"},
		{"TLS alert", fail(&net.OpError{Op: "remote error", Err: tls.AlertError(40)}), "TLS connection failed"},
		{"connection failure", fail(&net.OpError{Op: "dial", Err: errors.New("refused")}), "network error"},
		{"corrupt gzip", body(errReader{gzip.ErrHeader}), "decompression error"},
		{"truncated body", body(errReader{io.ErrUnexpectedEOF}), "network error"},
		{"oversized body", body(strings.NewReader(strings.Repeat(" ", maxBodyBytes+1))), "cap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hits := 0
			c := NewClient(WithRetryDelay(0), WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits++
				return tt.rt(r)
			})}))
			_, err := c.SearchSurveys(context.Background(), firstPage)
			var ue *UpstreamError
			if !errors.As(err, &ue) || !strings.Contains(ue.Message, tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if strings.Contains(ue.Message, "cis.es") {
				t.Errorf("message leaks the URL: %s", ue.Message)
			}
			if hits != 1 {
				t.Errorf("%d requests, want 1", hits)
			}
		})
	}
}

func TestCanceledContextMakesNoRequest(t *testing.T) {
	c, hits := newTestClient(t, reply(200, emptySurveys))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.SearchSurveys(ctx, firstPage); !errors.Is(err, context.Canceled) || hits.Load() != 0 {
		t.Fatalf("err = %v, requests = %d", err, hits.Load())
	}
}

func TestRedirectGuard(t *testing.T) {
	const search = apiPrefix + "/surveys/search"
	const detail = apiPrefix + "/questions/2135%2F0%2F0055"
	tests := []struct {
		name     string
		status   int
		location string
		post     bool
		allowed  bool
	}{
		{"POST 307 to itself", 307, search, true, true},
		{"POST 308 to itself", 308, search, true, true},
		{"POST 301 to itself", 301, search, true, false},
		{"POST 302 to itself", 302, search, true, false},
		{"POST 303 to itself", 303, search, true, false},
		{"POST 307 elsewhere", 307, apiPrefix + "/questions/search", true, false},
		{"GET to itself", 302, detail + "?nestedFields=survey", false, true},
		{"GET to itself with equivalent query encoding", 302, detail + "?nestedFields=%73urvey", false, true},
		{"GET with decoded slashes", 302, apiPrefix + "/questions/2135/0/0055?nestedFields=survey", false, false},
		{"GET with changed query", 302, detail + "?nestedFields=taxonomies", false, false},
		{"GET without query", 302, detail, false, false},
		{"GET to robots-blocked path", 302, "/ws/v2/api/cis/estudio/1", false, false},
		{"GET to another origin", 302, "http://127.0.0.1:1" + detail + "?nestedFields=survey", false, false},
		{"GET with fragment", 302, detail + "?nestedFields=survey#x", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := true
			c, hits := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if first {
					first = false
					w.Header().Set("Location", tt.location)
					w.WriteHeader(tt.status)
					return
				}
				if tt.post {
					if b, _ := io.ReadAll(r.Body); r.Method != http.MethodPost || len(b) == 0 {
						t.Errorf("redirected as %s with %d body bytes", r.Method, len(b))
					}
					_, _ = io.WriteString(w, emptySurveys)
					return
				}
				_, _ = io.WriteString(w, `{"code":"2135/0/0055","title":"x"}`)
			})
			var err error
			if tt.post {
				_, err = c.SearchSurveys(context.Background(), firstPage)
			} else {
				_, err = c.GetQuestion(context.Background(), "2135/0/0055")
			}
			if tt.allowed {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "redirect blocked") || hits.Load() != 1 {
				t.Fatalf("err = %v, requests = %d", err, hits.Load())
			}
		})
	}

	t.Run("endless self redirect", func(t *testing.T) {
		c, hits := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.String(), http.StatusTemporaryRedirect)
		})
		if _, err := c.SearchSurveys(context.Background(), firstPage); err == nil || hits.Load() != maxRedirects+1 {
			t.Fatalf("err = %v, requests = %d", err, hits.Load())
		}
	})
}

func TestLoopbackOverrideIgnoresProxyAndForeignHosts(t *testing.T) {
	c := NewClient(WithBaseURL("HTTP://LOCALHOST:1"))
	tr := c.httpClient.Transport.(*http.Transport)
	if !c.IsLoopbackOverride() || tr.Proxy != nil {
		t.Fatal("a mixed-case loopback override must disable proxies")
	}
	for _, addr := range []string{"10.0.0.1:80", "example.com:80", "[::ffff:127.0.0.1]:80", "127.0.0.2:80"} {
		if _, err := tr.DialContext(context.Background(), "tcp", addr); err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Errorf("dial %s: err = %v, want it blocked", addr, err)
		}
	}
	if NewClient().IsLoopbackOverride() {
		t.Error("the default client is not an override")
	}
}
