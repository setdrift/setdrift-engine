// tests the ingest client's own parts, the agent's and the gatekeeper's tests run it against a fake ingest end to end

package uplink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// check that ingest's clients are made once and reused, not one transport per request
func TestIngestReusesClients(t *testing.T) {
	in := &Ingest{}
	mutual, plain := in.client(true), in.client(false)
	if in.client(true) != mutual || in.client(false) != plain || mutual == plain {
		t.Fatal("clients are not kept")
	}
}

// check that a 403 to a send asks for a renewal at the next Prepare
func TestIngestForbiddenRenews(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	store := &MemoryStore{}
	in := &Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: store, Version: "v0.5.0-test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	st, err := store.Load(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.Key, err = NewKey(); err != nil {
		t.Fatal(err)
	}
	if err := in.Prepare(ctx, st); err != nil || !in.Ready() {
		t.Fatalf("not enrolled: %v", err)
	}
	fake.Mu.Lock()
	fake.Status = http.StatusForbidden
	fake.Mu.Unlock()
	if got, _ := in.Send(ctx, Entry{ID: "0193b6f0-0000-7000-8000-000000000009"}); got != Retry {
		t.Fatalf("a 403 gave outcome %v, want a retry", got)
	}
	if !in.renewNow {
		t.Fatal("a 403 did not ask for a renewal")
	}
}

// check a 200 to a health report with an empty or blank body asks for nothing, and one that isn't JSON is an error that doesn't quote the body
func TestReportHealthAnswers(t *testing.T) {
	cases := []struct {
		name, body string
		fail, now  bool
	}{
		{"empty", "", false, false},
		{"blank", " \n\t", false, false},
		{"a request", `{"snapshot_now":true}`, false, true},
		{"a proxy's page", "<html>login acme-token</html>", true, false},
		{"cut short", `{"snapshot_now":`, true, false},
		{"a number for a bool", `{"snapshot_now":123456}`, true, false},
	}
	for _, tc := range cases {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, tc.body)
		}))
		in := &Ingest{URL: srv.URL, cert: &tls.Certificate{}, mutual: srv.Client()}
		reply, err := in.ReportHealth(context.Background(), agentprotocol.Health{})
		srv.Close()
		if (err != nil) != tc.fail || reply.SnapshotNow != tc.now {
			t.Errorf("%s: got %+v, %v", tc.name, reply, err)
		}
		if err != nil && (strings.Contains(err.Error(), "acme-token") || strings.Contains(err.Error(), "<") || strings.Contains(err.Error(), "123456")) {
			t.Errorf("%s: the error quotes the body: %v", tc.name, err)
		}
		// checking if a body that isnt JSON gets the error that says so
		if err != nil && !strings.Contains(err.Error(), "check --ingest-url") {
			t.Errorf("%s: want the error that the body isn't JSON, got %v", tc.name, err)
		}
	}
}

// cutAt gives back a handler that answers 200 with a Content-Length of 100 and only body, then closes the connection cleanly, as a server or proxy dropping it does
func cutAt(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n" + body)
		_ = rw.Flush()
		_ = c.Close()
	}
}

// check that a health answer cut off mid-body, by a dropped or reset connection or the request's deadline, comes back as that error, not as a body that isn't JSON, and quotes none of the body
func TestReportHealthCutOff(t *testing.T) {
	const part = `{"snapshot_now":"acme-token`
	cases := []struct {
		name string
		ctx  time.Duration
		h    http.HandlerFunc
		is   func(error) bool
	}{
		{"a reset connection", time.Minute, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			// closing the TCP connection under TLS with a linger of zero, a reset rather than TLS's own clean close
			if tc, ok := c.(*tls.Conn); ok {
				c = tc.NetConn()
			}
			if tcp, ok := c.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = c.Close()
		}, func(err error) bool {
			var ne net.Error
			return errors.As(err, &ne)
		}},
		{"a connection dropped mid-body", time.Minute, cutAt(part), func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }},
		{"a connection dropped before the body", time.Minute, cutAt(""), func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }},
		{"the request's deadline", 300 * time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	}
	for _, tc := range cases {
		srv := httptest.NewTLSServer(tc.h)
		in := &Ingest{URL: srv.URL, cert: &tls.Certificate{}, mutual: srv.Client()}
		ctx, cancel := context.WithTimeout(context.Background(), tc.ctx)
		_, err := in.ReportHealth(ctx, agentprotocol.Health{})
		cancel()
		srv.Close()
		// checking if its the error that cut it off, passed on, and none of the body
		if err == nil || !tc.is(err) || strings.Contains(err.Error(), "check --ingest-url") {
			t.Errorf("%s: want the error that cut it off, got %v", tc.name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "acme-token") || strings.Contains(err.Error(), "snapshot_now")) {
			t.Errorf("%s: the error quotes the body: %v", tc.name, err)
		}
	}
}

// cleanEndBody gives part of a JSON body, then waits for the deadline and ends cleanly, as a transport that read the terminating chunk before it saw the cancel does
type cleanEndBody struct {
	ctx  context.Context
	part *strings.Reader
}

func (b *cleanEndBody) Read(p []byte) (int, error) {
	if b.part.Len() > 0 {
		return b.part.Read(p)
	}
	<-b.ctx.Done()
	return 0, io.EOF
}
func (b *cleanEndBody) Close() error { return nil }

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReportHealthDeadlineCleanEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r,
			Body: &cleanEndBody{ctx: ctx, part: strings.NewReader(`{"snapshot_now":"acme-token`)}}, nil
	})}
	in := &Ingest{URL: "https://ingest.acme.test", cert: &tls.Certificate{}, mutual: c}
	_, err := in.ReportHealth(ctx, agentprotocol.Health{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}

// passed is a context whose deadline has passed while its timer hasnt fired, so its Err and Done say nothing yet
type passed struct{ context.Context }

func (passed) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// check that a body ending cleanly once the deadline passed, before the timer canceled anything, is the deadline for a health report and for enrollment, not a body that isn't JSON
func TestDeadlinePassedBeforeTimer(t *testing.T) {
	ctx := passed{context.Background()}
	answer := func(part string) *http.Client {
		return &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(part))}, nil
		})}
	}
	in := &Ingest{URL: "https://ingest.acme.test", cert: &tls.Certificate{}, mutual: answer(`{"snapshot_now":"acme-token`)}
	if _, err := in.ReportHealth(ctx, agentprotocol.Health{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("health: want DeadlineExceeded, got %v", err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	in = &Ingest{URL: "https://ingest.acme.test", TokenFile: tokenFile, plain: answer(`{"certificate":"acme-token`),
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	err = in.enroll(ctx, &State{Key: key})
	if !errors.Is(err, ErrSpentToken) || !strings.Contains(err.Error(), "couldn't be read: timeout") || strings.Contains(err.Error(), "acme-token") {
		t.Errorf("enrollment: want a spent token for the deadline that quotes nothing, got %v", err)
	}
}

// notJSONBodies are 200 answers that aren't ingest's JSON, each plants acme-token where a decoder error could quote it
var notJSONBodies = []struct{ name, body string }{
	{"a proxy's page", "<html>login acme-token</html>"},
	{"a string for an object", `"acme-token"`},
	{"a number for a string", `{"certificate":123456,"nonce":123456,"values":"acme-token"}`},
}

// quotesBody tells if err names a byte or value of a notJSONBodies body
func quotesBody(err error) bool {
	return strings.Contains(err.Error(), "acme-token") || strings.Contains(err.Error(), "<") || strings.Contains(err.Error(), "123456")
}

// answering gives back an ingest whose clients reach a server answering 200 with body
func answering(t *testing.T, body string) *Ingest {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &Ingest{URL: srv.URL, cert: &tls.Certificate{}, mutual: srv.Client(), plain: srv.Client(), Now: time.Now,
		HasCredential: func(s string) bool { return strings.Contains(s, "acme-secret") }}
}

// check that a renewal or recovery answered 200 with a body that isn't JSON is an error that says so and quotes none of the body
func TestRenewRecoverNotJSON(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range notJSONBodies {
		for call, run := range map[string]func(*Ingest) error{
			"renewal": func(in *Ingest) error { return in.renew(context.Background(), &State{Key: key}, key) },
			"recovery": func(in *Ingest) error {
				return in.recoverWith(context.Background(), &State{Key: key, ClusterID: "acme-cluster"}, key)
			},
		} {
			err := run(answering(t, tc.body))
			if err == nil {
				t.Fatalf("%s, %s: no error", call, tc.name)
			}
			if quotesBody(err) {
				t.Errorf("%s, %s: the error quotes the body: %v", call, tc.name, err)
			}
			if !strings.Contains(err.Error(), "the "+call+" 200") || !strings.Contains(err.Error(), "check --ingest-url") {
				t.Errorf("%s, %s: want the error that the body isn't JSON, got %v", call, tc.name, err)
			}
		}
	}
}

// check that a reported values answer that isn't JSON keeps the last list and logs an error that quotes none of the body
func TestReportedNotJSON(t *testing.T) {
	for _, tc := range notJSONBodies {
		var log strings.Builder
		in := answering(t, tc.body)
		in.Log = slog.New(slog.NewTextHandler(&log, nil))
		last := []agentprotocol.ReportedValue{{}}
		in.reported.values = last
		if got := in.Reported(context.Background()); len(got) != 1 {
			t.Errorf("%s: the last list wasn't kept: %v", tc.name, got)
		}
		if quotesBody(errors.New(log.String())) {
			t.Errorf("%s: the log quotes the body: %s", tc.name, log.String())
		}
		if !strings.Contains(log.String(), "check --ingest-url") {
			t.Errorf("%s: want the error that the body isn't JSON, got %s", tc.name, log.String())
		}
	}
}

// check that an enrollment answer cut off by the deadline spends the token and names the deadline, not a body that isn't JSON
func TestEnrollDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r,
			Body: &cleanEndBody{ctx: ctx, part: strings.NewReader(`{"certificate":"acme-token`)}}, nil
	})}
	in := &Ingest{URL: "https://ingest.acme.test", TokenFile: tokenFile, plain: c,
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	err = in.enroll(ctx, &State{Key: key})
	if !errors.Is(err, ErrSpentToken) || !strings.Contains(err.Error(), "couldn't be read: timeout") {
		t.Fatalf("want a spent token for the deadline, got %v", err)
	}
	if strings.Contains(err.Error(), "enrollment JSON") || strings.Contains(err.Error(), "acme-token") {
		t.Errorf("the reason isn't the deadline or quotes the body: %v", err)
	}
}

// ingestCalls is every request the client makes, by its path
var ingestCalls = map[string]func(ctx context.Context, in *Ingest, st *State) error{
	agentprotocol.PathEnroll: func(ctx context.Context, in *Ingest, st *State) error { return in.enroll(ctx, st) },
	agentprotocol.PathRenew:  func(ctx context.Context, in *Ingest, st *State) error { return in.renew(ctx, st, st.Key) },
	agentprotocol.PathRecoverChallenge: func(ctx context.Context, in *Ingest, st *State) error {
		return in.recoverWith(ctx, st, st.Key)
	},
	agentprotocol.PathRecover: func(ctx context.Context, in *Ingest, st *State) error { return in.recoverWith(ctx, st, st.Key) },
	agentprotocol.PathSnapshots: func(ctx context.Context, in *Ingest, _ *State) error {
		outcome, err := in.Send(ctx, Entry{ID: "0193b6f0-0000-7000-8000-000000000009"})
		if outcome != Retry {
			return nil
		}
		return err
	},
	agentprotocol.PathHealth: func(ctx context.Context, in *Ingest, _ *State) error {
		_, err := in.ReportHealth(ctx, agentprotocol.Health{})
		return err
	},
	// gives no error, it keeps the last list
	agentprotocol.PathReportedValues: func(ctx context.Context, in *Ingest, _ *State) error {
		in.reported.asked = time.Time{}
		in.Reported(ctx)
		return nil
	},
}

// check every request reacts to every status the same way: a 401 or 403 asks for a renewal, a Retry-After holds that path and reaches the caller's wait,
// and a 429 or 5xx is an error the caller backs off from, never one that asks for a renewal
func TestEveryCallTakesEveryStatus(t *testing.T) {
	statuses := []struct {
		code       int
		retryAfter string
		renew      bool
		held       time.Duration
	}{
		{code: http.StatusUnauthorized, renew: true},
		{code: http.StatusForbidden, renew: true},
		{code: http.StatusUnauthorized, retryAfter: "600", renew: true},
		{code: http.StatusTooManyRequests},
		{code: http.StatusTooManyRequests, retryAfter: "600", held: 10 * time.Minute},
		{code: http.StatusServiceUnavailable},
		{code: http.StatusServiceUnavailable, retryAfter: "600", held: 10 * time.Minute},
		{code: http.StatusInternalServerError},
		{code: http.StatusBadGateway},
		{code: http.StatusGatewayTimeout},
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, call := range ingestCalls {
		for _, s := range statuses {
			asked := 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// the recovery's challenge answers so the recovery itself can be asked
				if r.URL.Path != path {
					_, _ = io.WriteString(w, `{"nonce":"acme"}`)
					return
				}
				asked++
				if s.retryAfter != "" {
					w.Header().Set("Retry-After", s.retryAfter)
				}
				w.WriteHeader(s.code)
			}))
			key, err := NewKey()
			if err != nil {
				t.Fatal(err)
			}
			now := time.Unix(1765900000, 0)
			in := &Ingest{URL: srv.URL, TokenFile: tokenFile, Now: func() time.Time { return now }, cert: &tls.Certificate{}, plain: srv.Client(), mutual: srv.Client(),
				Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
			st := &State{Key: key, ClusterID: "cl-acme"}
			name := fmt.Sprintf("%s %d %q", path, s.code, s.retryAfter)
			err = call(context.Background(), in, st)
			if asked != 1 || (err == nil && path != agentprotocol.PathReportedValues) {
				t.Errorf("%s: asked %d, error %v", name, asked, err)
			}
			if in.renewNow != s.renew {
				t.Errorf("%s: renew at once %v, want %v", name, in.renewNow, s.renew)
			}
			check := func(when string, err error) {
				if path == agentprotocol.PathReportedValues {
					return
				}
				wait := Wait(err, 0)
				if (s.held == 0 && wait != 0) || (s.held > 0 && (wait < s.held-time.Minute || wait > s.held*13/10)) {
					t.Errorf("%s %s: the caller waits %s, want %s: %v", name, when, wait, s.held, err)
				}
			}
			check("at once", err)
			now = now.Add(time.Minute)
			err = call(context.Background(), in, st)
			if want := map[bool]int{true: 1, false: 2}[s.held > 0]; asked != want {
				t.Errorf("%s: asked %d a minute later, want %d", name, asked, want)
			}
			check("a minute later", err)
			// past the wait and its jitter the path is asked again
			now = now.Add(s.held + s.held/10)
			was := asked
			_ = call(context.Background(), in, st)
			if asked != was+1 {
				t.Errorf("%s: not asked again after the wait", name)
			}
			srv.Close()
		}
	}
}

// check that every path of the protocol has a row above, and that only do sends a request, so a new call takes the same statuses
func TestEveryCallIsCovered(t *testing.T) {
	var paths int
	files, err := filepath.Glob("../../pkg/agentprotocol/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?m)^\s*(?:const )?Path\w+ += "([^"]+)"`).FindAllStringSubmatch(string(b), -1) {
			paths++
			if ingestCalls[m[1]] == nil {
				t.Errorf("%s has no row in ingestCalls", m[1])
			}
		}
	}
	if paths != len(ingestCalls) {
		t.Fatalf("the protocol has %d paths, the table %d", paths, len(ingestCalls))
	}
	sends := regexp.MustCompile(`\.(Do|RoundTrip|Get|Post|PostForm|Head)\(`)
	files, err = filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if sends.MatchString(line) && !strings.Contains(line, "Header.Get") && !strings.Contains(line, "in.do(") {
				found = append(found, strings.TrimSpace(line))
			}
		}
	}
	if len(found) != 1 || found[0] != "res, err := c.Do(req)" {
		t.Fatalf("requests sent outside do: %q", found)
	}
}

// check that a certificate ingest just gave clears an earlier refusal, so a 401 while enrolling doesnt renew the new one
func TestNewCertificateClearsARefusal(t *testing.T) {
	leaf := &x509.Certificate{NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	in := &Ingest{Now: time.Now, renewNow: true, refused: true}
	in.install(&tls.Certificate{Leaf: leaf}, false)
	if !in.renewNow {
		t.Fatal("loading the saved certificate dropped the refusal")
	}
	in.install(&tls.Certificate{Leaf: leaf}, true)
	if in.renewNow || in.refused {
		t.Fatal("a new certificate is renewed or enrolled again")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
