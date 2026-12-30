// sends snapshots to the gatekeeper, the collector's only destination when the agent runs as two pods (the chart's topology: split)
// the collector holds no SetDrift key or certificate then, the gatekeeper checks each snapshot against its contract and seals, signs and uploads it
// before every send the collector proves its own NetworkPolicy is enforced, a policy on a cluster whose network plugin ignores it does nothing and says nothing

package agent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// ErrPolicyNotEnforced means the collector reached an address its NetworkPolicy forbids, so nothing limits where it can send what it reads
var ErrPolicyNotEnforced = errors.New("the collector's NetworkPolicy isn't enforced")

// Gate is the gatekeeper destination
type Gate struct {
	// Address is the gatekeeper's submit address, like 10.96.12.7:8080, an IP, the collector never resolves a name
	Address string
	// Forbidden are addresses the NetworkPolicy must keep the collector from: the gatekeeper's canary port and the cluster's DNS
	// the canary is on the same pod as Address, so when Address connects and the canary doesnt, only the policy is between them
	Forbidden []string
	// TokenFile holds the collector's ServiceAccount token made for the gatekeeper, a projected volume the kubelet renews, read on every send
	// the gatekeeper refuses a snapshot without it, so no other pod can post one in the collector's name
	TokenFile string
	// Stop is called when the policy isnt enforced, cmd/agent writes the termination message and exits, nil only returns the error
	Stop func(error)
	Log  *slog.Logger
	// how long one dial may take and how many times a forbidden address must connect in a row before its called open, zero means 2 seconds and 5 tries
	DialTimeout time.Duration
	Tries       int
	// the wait between tries, zero means 2 seconds
	TryEvery time.Duration
	// after waits between tries, nil is time.After, a test sets it to wait for what it controls instead of a timer
	after func(time.Duration) <-chan time.Time

	once   sync.Once
	client *http.Client
}

// NewGate takes the gatekeeper Service's name and gives back the destination, reading the addresses the kubelet put in the pod's environment for that Service
// the Service has a port named submit and one named canary, and the cluster's DNS addresses from /etc/resolv.conf are forbidden too
func NewGate(service string, getenv func(string) string, log *slog.Logger) (*Gate, error) {
	prefix := strings.ToUpper(strings.ReplaceAll(service, "-", "_"))
	host, submit, canary := getenv(prefix+"_SERVICE_HOST"), getenv(prefix+"_SERVICE_PORT_SUBMIT"), getenv(prefix+"_SERVICE_PORT_CANARY")
	if net.ParseIP(host) == nil || submit == "" || canary == "" {
		return nil, fmt.Errorf("the gatekeeper Service %s isn't in this pod's environment (%s_SERVICE_HOST and its submit and canary ports): "+
			"the Service must exist before this pod starts, and the pod needs enableServiceLinks, or set the address with --gate-address and --gate-canary-address", service, prefix)
	}
	g := &Gate{Address: net.JoinHostPort(host, submit), Forbidden: []string{net.JoinHostPort(host, canary)}, Log: log}
	g.Forbidden = append(g.Forbidden, Nameservers()...)
	return g, nil
}

// Nameservers gives back the pod's DNS servers as TCP addresses, which the collector's NetworkPolicy must block
func Nameservers() []string { return nameservers("/etc/resolv.conf") }

// nameservers gives back each nameserver in a resolv.conf as its TCP address, none when the file cant be read
func nameservers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" && net.ParseIP(fields[1]) != nil {
			out = append(out, net.JoinHostPort(fields[1], "53"))
		}
	}
	return out
}

// Name says where the gatekeeper is
func (g *Gate) Name() string { return "gatekeeper " + g.Address }

// CheckPolicy proves the collector's NetworkPolicy is enforced: the gatekeeper's submit port must connect and no forbidden address may
// a forbidden address counts as open only when it connects on every try, a network plugin can take a moment to program a new pod's policy
// it gives back ErrPolicyNotEnforced when one is open, another error when the gatekeeper cant be reached, which proves nothing either way
func (g *Gate) CheckPolicy(ctx context.Context) error {
	timeout, tries, every := g.DialTimeout, g.Tries, g.TryEvery
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if tries <= 0 {
		tries = 5
	}
	if every <= 0 {
		every = 2 * time.Second
	}
	after := g.after
	if after == nil {
		after = time.After
	}
	if !dials(ctx, g.Address, timeout) {
		return fmt.Errorf("the gatekeeper at %s can't be reached, nothing is sent until it can", g.Address)
	}
	for _, addr := range g.Forbidden {
		open := true
		// going over the tries, one blocked dial is enough to know the policy is there
		for i := 0; i < tries && open; i++ {
			if i > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-after(every):
				}
			}
			open = dials(ctx, addr, timeout)
		}
		if open {
			return fmt.Errorf("%w: it reached %s, which the policy forbids. The cluster's network plugin doesn't enforce NetworkPolicy, or the collector's policy was removed or widened. "+
				"Nothing limits where the collector can send what it reads, so it won't run. Install a network plugin that enforces NetworkPolicy, or set topology=single", ErrPolicyNotEnforced, addr)
		}
	}
	return nil
}

// dials tells if a TCP connection to addr opens within timeout
func dials(ctx context.Context, addr string, timeout time.Duration) bool {
	d := net.Dialer{Timeout: timeout}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Send checks the policy, posts one snapshot to the gatekeeper and turns its answer into an outcome
// the signature isnt sent, the collector's key is a throwaway, the gatekeeper seals and signs with the enrolled one
func (g *Gate) Send(ctx context.Context, e Entry) (Outcome, error) {
	if err := g.CheckPolicy(ctx); err != nil {
		if errors.Is(err, ErrPolicyNotEnforced) && g.Stop != nil {
			g.Stop(err)
		}
		return Retry, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+g.Address+"/v1/snapshots", bytes.NewReader(e.Body))
	if err != nil {
		return Retry, err
	}
	req.Header.Set("Content-Type", ContentType)
	req.Header.Set("Content-Encoding", agentprotocol.ContentEncoding)
	req.Header.Set(agentprotocol.HeaderSnapshotID, e.ID)
	// the token is read each time, the kubelet replaces it before it expires, and its never logged
	token, err := os.ReadFile(g.TokenFile)
	if err != nil {
		return Retry, fmt.Errorf("the collector's token for the gatekeeper can't be read, nothing is sent until it can: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	res, err := g.httpClient().Do(req)
	if err != nil {
		return Retry, uplink.ServerError(err)
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
	switch res.StatusCode {
	case http.StatusOK:
		return Delivered, nil
	case http.StatusUnprocessableEntity:
		return Drop, errors.New("the gatekeeper refused it for good: ingest wouldn't take it, or it's the snapshot whose lockdown was acknowledged")
	case http.StatusUnauthorized:
		return Retry, errors.New("the gatekeeper didn't accept the collector's token. The gatekeeper's log says why; " +
			"if the cluster rotated its ServiceAccount signing keys, run kubectl get --raw /openid/v1/jwks > keys.json and helm upgrade with --set-file gatekeeper.serviceAccountKeys=keys.json")
	case http.StatusLocked:
		return Retry, fmt.Errorf("the gatekeeper is locked down (lockdown %s): a snapshot broke its contract, and nothing leaves the cluster until it's acknowledged. "+
			"kubectl describe the gatekeeper pod for the rule and the object", lockdownID(res.Header.Get("X-SetDrift-Lockdown")))
	}
	// the gatekeeper says how long ingest asked it to wait, or its own backoff, the collector waits at least that long
	return Retry, uplink.WithRetryAfter(fmt.Errorf("the gatekeeper answered %d, trying again", res.StatusCode), res, time.Now())
}

// SnapshotRequested asks the gatekeeper whether ingest asked for a snapshot, the gatekeeper answers yes once per request
// a gatekeeper older than the question answers 404, which reads as no
// nothing the cluster holds is sent, only the collector's token
func (g *Gate) SnapshotRequested(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+g.Address+"/v1/snapshot-request", http.NoBody)
	if err != nil {
		return false, err
	}
	token, err := os.ReadFile(g.TokenFile)
	if err != nil {
		return false, fmt.Errorf("the collector's token for the gatekeeper can't be read: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	res, err := g.httpClient().Do(req)
	if err != nil {
		return false, uplink.ServerError(err)
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
	switch res.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNoContent, http.StatusNotFound, http.StatusMethodNotAllowed:
		return false, nil
	case http.StatusUnauthorized:
		return false, errors.New("the gatekeeper didn't accept the collector's token")
	}
	return false, fmt.Errorf("the gatekeeper answered %d", res.StatusCode)
}

// httpClient gives back the client for the gatekeeper, made once
// no proxy and no redirect, the collector talks to the gatekeeper's address and nothing else
func (g *Gate) httpClient() *http.Client {
	g.once.Do(func() {
		g.client = &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConns: 1, IdleConnTimeout: time.Minute},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	})
	return g.client
}

// lockdownID gives back a lockdown id fit for a log line, 8 hex digits or "unknown"
func lockdownID(s string) string {
	if len(s) != 8 || strings.Trim(s, "0123456789abcdef") != "" {
		return "unknown"
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
