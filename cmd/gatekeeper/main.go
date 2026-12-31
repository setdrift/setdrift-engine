// Command setdrift-gatekeeper runs beside the collector and is the only pod that can reach SetDrift ingest
// it checks each snapshot the collector posts against its compiled-in contract, and seals, signs and forwards the ones that keep it, read its flags with --help
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/pflag"

	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/internal/gatekeeper"
	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/memlimit"
	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/internal/version"
)

// options are the gatekeeper's flags, each one line in --help and in the chart's values
// none of them changes the contract
type options struct {
	listen, canary string
	dir, stateFile string
	ingestURL      string
	ingestCA       string
	tokenFile      string
	keyRotation    time.Duration
	healthInterval time.Duration
	acknowledge    string
	// how the collector is told from anything else that reaches the submit port
	keysFile, audience, collector string
	bufferDir                     string
	bufferMaxSize                 string
	bufferMaxAge                  time.Duration
}

func main() {
	var o options
	// invoking newFlags, its defined below
	fs, printContract, showVersion := newFlags(&o)
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	switch {
	case *showVersion:
		fmt.Println("setdrift-gatekeeper", version.Version, "contract", contract.ContractVersion)
		return
	case *printContract:
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(contract.Describe())
		return
	case fs.NArg() == 1 && fs.Arg(0) == "status":
		os.Exit(status(o.listen))
	case fs.NArg() != 0:
		fmt.Fprintln(os.Stderr, "setdrift-gatekeeper takes no arguments but status")
		os.Exit(2)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if soft := memlimit.Set(os.Getenv); soft > 0 {
		log.Info("soft memory limit set from the container's", "bytes", soft)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o, log); err != nil {
		log.Error("stopped", "error", errclass.Replace(err, errclass.Network))
		os.Exit(1)
	}
}

// newFlags takes the options and gives back the gatekeeper's flag set filling them, and the --print-contract and --version flags
// the chart's args test parses what the chart renders with this same set
func newFlags(o *options) (*pflag.FlagSet, *bool, *bool) {
	fs := pflag.NewFlagSet("setdrift-gatekeeper", pflag.ContinueOnError)
	fs.StringVar(&o.listen, "listen", ":8080", "Address the collector posts snapshots to")
	fs.StringVar(&o.canary, "canary-listen", ":8081", "Address the collector must not be able to reach; it dials it to prove its NetworkPolicy is enforced")
	fs.StringVar(&o.dir, "dir", "/var/lib/setdrift-agent/gate", "Directory for the lockdown record and the cluster fingerprint")
	fs.StringVar(&o.bufferDir, "buffer-dir", "/var/lib/setdrift-agent/buffer", "Directory that holds sealed snapshots until ingest takes them, the single agent's buffer directory, so either sends what the other left")
	fs.StringVar(&o.bufferMaxSize, "buffer-max-size", "200Mi", "Most the buffer holds, oldest snapshots dropped first past it")
	fs.DurationVar(&o.bufferMaxAge, "buffer-max-age", 24*time.Hour, "Oldest a buffered snapshot gets before it is dropped")
	fs.StringVar(&o.stateFile, "state-file", "/var/lib/setdrift-agent/state/state.json", "File the gatekeeper keeps its signing key, certificate and snapshot sequence in")
	fs.StringVar(&o.ingestURL, "ingest-url", "", "Base URL of SetDrift ingest, like https://ingest.example.com; required")
	fs.StringVar(&o.ingestCA, "ingest-ca-file", "", "PEM file of CAs to trust for ingest's certificate, for a self-signed ingest; empty uses the system roots")
	fs.StringVar(&o.tokenFile, "enrollment-token-file", "/var/run/setdrift-agent/enrollment/token", "File holding the one-time enrollment token, read only until the gatekeeper is enrolled")
	fs.DurationVar(&o.keyRotation, "key-rotation", 90*24*time.Hour, "Age at which the gatekeeper replaces its signing key; 0 never rotates")
	fs.DurationVar(&o.healthInterval, "health-interval", time.Minute, "Time between health reports to ingest, and certificate renewal checks")
	fs.StringVar(&o.acknowledge, "acknowledge", "", "Id of the lockdown you acknowledge, from the pod's event; the gatekeeper forwards again and refuses that one snapshot for good")
	fs.StringVar(&o.keysFile, "service-account-keys-file", "/etc/setdrift-gatekeeper/keys/jwks.json", "File holding the cluster's public ServiceAccount signing keys as a JWKS (kubectl get --raw /openid/v1/jwks); the collector's token is verified against them, offline")
	fs.StringVar(&o.audience, "collector-audience", "setdrift-gatekeeper", "Audience the collector's token must be made for")
	fs.StringVar(&o.collector, "collector", "", "The collector's ServiceAccount, like system:serviceaccount:setdrift:setdrift-agent; a submit from anything else is refused; required")
	return fs, fs.Bool("print-contract", false, "Print the compiled-in contract as JSON and exit"), fs.Bool("version", false, "Print the version and exit")
}

// status is the readiness probe: it asks the running gatekeeper for its status, prints it and gives back 1 while its locked down
// the kubelet puts what a failed probe printed in a Warning event on the pod, so the customer sees the lockdown without the gatekeeper holding any permission
func status(listen string) int {
	_, port, _ := strings.Cut(listen, ":")
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	res, err := c.Get("http://127.0.0.1:" + port + gatekeeper.PathStatus)
	if err != nil {
		fmt.Println("the gatekeeper isn't answering yet")
		return 1
	}
	defer func() { _ = res.Body.Close() }()
	text, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	fmt.Print(string(text))
	if res.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// byteSize reads a size written the way Kubernetes writes one, like 200Mi, 1Gi or 500M, and gives back its bytes
// its the gatekeeper's own reader so the binary links no Kubernetes library, which would change it whenever one is updated
func byteSize(s string) (int64, error) {
	units := []struct {
		suffix string
		bytes  float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"", 1}}
	for _, u := range units {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseFloat(num, 64)
		// checking its a plain positive number that fits, 1e3 and the like arent sizes anyone writes
		if err != nil || strings.ContainsAny(num, "eE+-") || n <= 0 || n*u.bytes >= 1<<62 {
			break
		}
		return int64(n * u.bytes), nil
	}
	return 0, fmt.Errorf("%q isn't a size like 200Mi or 1Gi", s)
}

// stopWithin is how long stopping waits for requests in flight, inside Kubernetes' default grace period of 30 seconds
const stopWithin = 20 * time.Second

// stop shuts the servers down, waiting up to within for what theyre serving, then closes whats left
func stop(within time.Duration, servers ...*http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
	}
}

// run takes the flags and runs the gatekeeper until ctx ends
func run(ctx context.Context, o options, log *slog.Logger) error {
	u, err := url.Parse(o.ingestURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("--ingest-url must be an https:// base URL with a host and no user, password, query or fragment")
	}
	maxSize, err := byteSize(o.bufferMaxSize)
	if err != nil {
		return fmt.Errorf("--buffer-max-size: %w", err)
	}
	buf := &uplink.Buffer{Dir: o.bufferDir, MaxBytes: maxSize, MaxAge: o.bufferMaxAge, Log: log}
	if err := buf.Open(); err != nil {
		return fmt.Errorf("buffer: %w", err)
	}
	if !strings.HasPrefix(o.collector, "system:serviceaccount:") || strings.Count(o.collector, ":") != 3 || o.audience == "" {
		return errors.New("--collector must be the collector's ServiceAccount, like system:serviceaccount:setdrift:setdrift-agent, and --collector-audience can't be empty")
	}
	auth := &gatekeeper.Verifier{KeysFile: o.keysFile, Audience: o.audience, Subject: o.collector}
	if err := auth.Load(); err != nil {
		return fmt.Errorf("--service-account-keys-file: %w. The gatekeeper takes snapshots only from the collector, and needs the cluster's signing keys to know it: "+
			"kubectl get --raw /openid/v1/jwks > keys.json, then helm upgrade with --set-file gatekeeper.serviceAccountKeys=keys.json", err)
	}
	g := &gatekeeper.Gate{Auth: auth, Buffer: buf, Store: &uplink.FileStore{Path: o.stateFile}, Dir: o.dir, Acknowledge: o.acknowledge, Version: version.Version, Log: log}
	in := &uplink.Ingest{URL: strings.TrimSuffix(u.String(), "/"), TokenFile: o.tokenFile, Store: g.Store, Fingerprint: g.Fingerprint,
		RotateAfter: o.keyRotation, Version: version.Version, Log: log, Buffered: g.Pending,
		HasCredential: func(s string) bool { return contract.Detect(s) != "" }}
	if o.ingestCA != "" {
		pem, err := os.ReadFile(o.ingestCA)
		if err != nil {
			return fmt.Errorf("--ingest-ca-file: %w", err)
		}
		in.RootCAs = x509.NewCertPool()
		if !in.RootCAs.AppendCertsFromPEM(pem) {
			return errors.New("--ingest-ca-file holds no PEM certificate")
		}
	}
	g.Uplink = in
	if err := g.Init(ctx); err != nil {
		return err
	}
	errs := make(chan error, 2)
	// a snapshot can take minutes to arrive and to forward, so only the header has a deadline
	submit := &http.Server{Addr: o.listen, Handler: g.Handler(), ReadHeaderTimeout: 10 * time.Second}
	canary := &http.Server{Addr: o.canary, Handler: gatekeeper.Canary(), ReadHeaderTimeout: 10 * time.Second}
	for _, srv := range []*http.Server{submit, canary} {
		go func() { errs <- srv.ListenAndServe() }()
	}
	// letting a snapshot already being forwarded finish, within the pod's 30 second grace period
	defer stop(stopWithin, submit, canary)
	log.Info("started", "version", version.Version, "contract", contract.ContractVersion, "ingest", in.URL, "lockedDown", g.Locked() != nil)
	tick := time.NewTicker(max(o.healthInterval, time.Second))
	defer tick.Stop()
	// the first tick now, after listening so a slow ingest never delays readiness, the cluster shows as back at once
	g.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errs:
			// either listener stopping stops the gatekeeper, a canary that isnt listening would make an unenforced policy look enforced
			return fmt.Errorf("listener: %w", err)
		case <-tick.C:
			g.Tick(ctx)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
