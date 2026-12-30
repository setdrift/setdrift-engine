// Command setdrift-agent runs in a cluster and sends signed snapshots to one destination, read its flags with --help
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/dynamic"
	authorizationv1 "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/client-go/kubernetes/typed/core/v1"
	rbacv1 "k8s.io/client-go/kubernetes/typed/rbac/v1"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"setdrift.io/setdrift-engine/internal/agent"
	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/cloudread"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// terminationLog is where Kubernetes reads a container's termination message, kubectl describe pod shows it
const terminationLog = "/dev/termination-log"

// options are the agent's flags, each one line in --help and in the chart's values
type options struct {
	clusterName    string
	destination    string
	settle         time.Duration
	interval       time.Duration
	healthInterval time.Duration
	bufferDir      string
	bufferMaxSize  string
	bufferMaxAge   time.Duration
	metricsAddr    string
	namespace      string
	stateFile      string
	// where the gatekeeper is, with --destination gate: its Service's name, or its two addresses
	gateService, gateAddress, gateCanary, gateToken string
	kubeconfig                                      string
	kubeContext                                     string
	dir                                             string
	s3                                              agent.S3Options
	ingestURL                                       string
	ingestCA                                        string
	tokenFile                                       string
	keyRotation                                     time.Duration
	// changeCapture turns on the hand edit detector, changeCaptureMax caps the objects it tracks
	changeCapture    bool
	changeCaptureMax int
	// what each capture leaves out, read into collect.Limits by limits below
	configMaps                      string
	excludeNamespaces, excludeKinds []string
	// cloud turns on the inline cloud read, the rest name the cluster in its cloud, each the chart's cloud.* value
	cloud                                                    bool
	cloudProvider, cloudCluster, cloudLocation, cloudProject string
	cloudResourceGroup                                       string
	cloudTimeout                                             time.Duration
}

func main() {
	var o options
	fs := pflag.NewFlagSet("setdrift-agent", pflag.ContinueOnError)
	fs.StringVar(&o.clusterName, "cluster-name", "", "Name recorded in each snapshot for this cluster")
	fs.StringVar(&o.destination, "destination", "", "Where snapshots go: s3, ingest (the SetDrift beta) or dir, or gate when the agent runs as a collector beside a gatekeeper; required")
	fs.DurationVar(&o.settle, "settle", 60*time.Second, "Quiet time after a change before a snapshot is taken")
	fs.DurationVar(&o.interval, "interval", time.Hour, "Time between full snapshots, taken whether or not anything changed, each at the same point in the interval for a cluster")
	fs.DurationVar(&o.healthInterval, "health-interval", time.Minute, "Time between health reports to ingest, and certificate renewal checks")
	fs.StringVar(&o.bufferDir, "buffer-dir", "/var/lib/setdrift-agent/buffer", "Directory that holds snapshots until the destination takes them")
	fs.StringVar(&o.bufferMaxSize, "buffer-max-size", "200Mi", "Most the buffer holds, oldest snapshots dropped first past it")
	fs.DurationVar(&o.bufferMaxAge, "buffer-max-age", 24*time.Hour, "Oldest a buffered snapshot gets before it is dropped")
	fs.StringVar(&o.metricsAddr, "metrics-address", "", "Address for a Prometheus /metrics endpoint, like :9090; empty turns it off")
	fs.StringVar(&o.namespace, "namespace", os.Getenv("POD_NAMESPACE"), "The agent's namespace, whose RoleBindings its self-check reads (default: the pod's namespace)")
	fs.StringVar(&o.stateFile, "state-file", "/var/lib/setdrift-agent/state/state.json", "File the agent keeps its signing key, certificate and snapshot sequence in; empty keeps them in memory, for a test run outside a cluster")
	fs.StringVar(&o.kubeconfig, "kubeconfig", "", "Kubeconfig to use outside a cluster; in a pod the agent uses its ServiceAccount")
	fs.StringVar(&o.kubeContext, "context", "", "Kubeconfig context to use with --kubeconfig; empty uses the current context")
	fs.StringVar(&o.ingestURL, "ingest-url", "", "Base URL of SetDrift ingest, like https://ingest.example.com, with --destination ingest")
	fs.StringVar(&o.ingestCA, "ingest-ca-file", "", "PEM file of CAs to trust for ingest's certificate, for a self-signed ingest; empty uses the system roots")
	fs.StringVar(&o.tokenFile, "enrollment-token-file", "/var/run/setdrift-agent/enrollment/token", "File holding the one-time enrollment token, read only until the agent is enrolled")
	fs.DurationVar(&o.keyRotation, "key-rotation", 90*24*time.Hour, "Age at which the agent replaces its signing key; 0 never rotates")
	fs.BoolVar(&o.changeCapture, "change-capture", false, "Watch GitOps-owned objects for hand edits, writes by anyone other than their Argo CD or Flux controller or the cluster, and log and count each one")
	fs.IntVar(&o.changeCaptureMax, "change-capture-max-objects", agent.DefaultChangeCaptureMaxObjects, "Most GitOps-owned objects change capture tracks; past it more aren't tracked and setdrift_agent_change_capture_untracked_total counts them")
	fs.StringVar(&o.configMaps, "configmaps", string(collect.ConfigMapValues), "How much of each ConfigMap is read: values, or keys to drop every value as each is decoded")
	fs.StringSliceVar(&o.excludeNamespaces, "exclude-namespaces", nil, "Namespaces never read, left out of every list and watch; comma-separated")
	fs.StringSliceVar(&o.excludeKinds, "exclude-kinds", nil, "Kinds never read, Kind for the core group or Kind.group, like ConfigMap or Certificate.cert-manager.io; comma-separated")
	fs.StringVar(&o.gateService, "gate-service", "", "Name of the gatekeeper's Service, with --destination gate; its address comes from the pod's environment, never from DNS")
	fs.StringVar(&o.gateAddress, "gate-address", "", "Address the gatekeeper takes snapshots on, like 10.96.12.7:8080, in place of --gate-service")
	fs.StringVar(&o.gateToken, "gate-token-file", "/var/run/secrets/setdrift.io/gatekeeper/token", "File holding this pod's ServiceAccount token made for the gatekeeper, with --destination gate")
	fs.StringVar(&o.gateCanary, "gate-canary-address", "", "Address of the gatekeeper's canary port, which the collector's NetworkPolicy must block, with --gate-address")
	fs.StringVar(&o.dir, "dir", "", "Directory to write snapshots and .sig files to, with --destination dir")
	fs.StringVar(&o.s3.Bucket, "s3-bucket", "", "Bucket to write snapshots to, with --destination s3")
	fs.StringVar(&o.s3.Prefix, "s3-prefix", "", "Key prefix in the bucket, like clusters/acme")
	fs.StringVar(&o.s3.Region, "s3-region", "", "The bucket's region")
	fs.StringVar(&o.s3.Endpoint, "s3-endpoint", "", "Endpoint of an S3-compatible store, like MinIO; empty for AWS")
	fs.BoolVar(&o.s3.PathStyle, "s3-path-style", false, "Use path-style bucket addressing, which most S3-compatible stores need")
	fs.BoolVar(&o.cloud, "cloud", false, "Read the cloud around the cluster on EKS, AKS or GKE into each snapshot, read-only, through the pod's workload identity")
	fs.StringVar(&o.cloudProvider, "cloud-provider", "", "The cluster's cloud, with --cloud: aws, azure or gcp")
	fs.StringVar(&o.cloudCluster, "cloud-cluster", "", "The cluster's name in its cloud, with --cloud")
	fs.StringVar(&o.cloudLocation, "cloud-location", "", "The cluster's region or zone, with --cloud (default on EKS: the region in the token's issuer)")
	fs.StringVar(&o.cloudProject, "cloud-project", "", "The GKE cluster's project or the AKS cluster's subscription, with --cloud (default: from the nodes)")
	fs.StringVar(&o.cloudResourceGroup, "cloud-resource-group", "", "The AKS cluster's resource group, with --cloud")
	fs.DurationVar(&o.cloudTimeout, "cloud-timeout", cloudread.DefaultTimeout, "Most one cloud read takes; what isn't read by then is reported, and the snapshot goes out on time")
	showVersion := fs.Bool("version", false, "Print the version and exit")
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if *showVersion {
		fmt.Println("setdrift-agent", version.Version)
		return
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o, log); err != nil {
		log.Error("stopped", "error", err.Error())
		// the reason goes in the termination message too, so kubectl describe pod shows it beside CrashLoopBackOff; outside a pod theres no file to write
		_ = os.WriteFile(terminationLog, []byte(err.Error()), 0)
		os.Exit(1)
	}
}

// run takes the flags and runs the agent until ctx ends
func run(ctx context.Context, o options, log *slog.Logger) error {
	maxSize, err := resource.ParseQuantity(o.bufferMaxSize)
	if err != nil {
		return fmt.Errorf("--buffer-max-size: %w", err)
	}
	if o.settle <= 0 || o.interval <= 0 {
		return errors.New("--settle and --interval must be more than zero")
	}
	if o.changeCapture && o.changeCaptureMax <= 0 {
		return errors.New("--change-capture-max-objects must be more than zero")
	}
	// invoking limits to read what the captures leave out, its defined below
	lim, err := limits(o)
	if err != nil {
		return err
	}
	// invoking cloudReader to check the cloud flags, its defined below
	cloud, err := cloudReader(o, log)
	if err != nil {
		return err
	}
	cfg, err := restConfig(o.kubeconfig, o.kubeContext)
	if err != nil {
		return err
	}
	// the agent shares the API server with everything else, so its client stays modest
	cfg.QPS, cfg.Burst = 20, 40
	cfg.UserAgent = "setdrift-agent/" + version.Version
	// the API's deprecation warnings, like for v1 Endpoints, would fill the log on every capture
	cfg.WarningHandler = rest.NoWarnings{}
	dc, err := discover.New(cfg)
	if err != nil {
		return err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	md, err := metadata.NewForConfig(cfg)
	if err != nil {
		return err
	}
	coreClient, err := v1.NewForConfig(cfg)
	if err != nil {
		return err
	}
	authz, err := authorizationv1.NewForConfig(cfg)
	if err != nil {
		return err
	}
	rbac, err := rbacv1.NewForConfig(cfg)
	if err != nil {
		return err
	}
	buf := &agent.Buffer{Dir: o.bufferDir, MaxBytes: maxSize.Value(), MaxAge: o.bufferMaxAge, Log: log}
	if err := buf.Open(); err != nil {
		return fmt.Errorf("buffer: %w", err)
	}
	capturer := &agent.Capturer{Collector: &collect.ClusterCollector{Discovery: dc, Dynamic: dyn, Metadata: md, Limits: lim},
		Dynamic: dyn, ClusterName: o.clusterName, Version: version.Version,
		// without Secrets, the Secrets the objects name say what a restore must supply
		SecretReferences: true}
	var store agent.Store = &agent.FileStore{Path: o.stateFile}
	// checking if theres no state file, if so the key and chain last only as long as this run
	if o.stateFile == "" {
		store = &agent.MemoryStore{}
	}
	dest, err := destination(ctx, o, store, capturer, buf, log)
	if err != nil {
		return err
	}
	w := &agent.Watcher{Discovery: dc, Metadata: md, Dynamic: dyn, Changes: make(chan struct{}, 1), Log: log, Limits: lim}
	// checking if change capture is on, if so the watch finds hand edits to GitOps-owned objects
	if o.changeCapture {
		w.Detector = &agent.Detector{MaxObjects: o.changeCaptureMax, Log: log}
	}
	_, collector := dest.(*agent.Gate)
	a := &agent.Agent{
		Collector:      collector,
		Capturer:       capturer,
		Store:          store,
		Buffer:         buf,
		Dest:           dest,
		Changes:        w.Changes,
		ChangeCapture:  w.Detector,
		Cloud:          cloud,
		Settle:         o.settle,
		Interval:       o.interval,
		HealthInterval: o.healthInterval,
		Version:        version.Version,
		Log:            log,
		// the chart sets SERVICE_ACCOUNT from the pod's spec, so the check knows which RoleBindings name the agent
		// the chart sets RBAC_GROUPS to how its ClusterRole got its custom resource groups, so a group the agent can't read gets a command that grants it
		RBACMode: os.Getenv("RBAC_GROUPS"),
		SelfCheck: &agent.SelfCheck{Authorization: authz, RBAC: rbac, Namespaces: coreClient.Namespaces(),
			Namespace: o.namespace, ServiceAccount: os.Getenv("SERVICE_ACCOUNT"), Discovery: dc, Limits: lim, Dynamic: dyn},
		Refresh: func(ctx context.Context) {
			// forgetting the types read so far, so the watch and the capture both see ones added since, like a new CRD
			dc.Invalidate()
			if err := w.Start(ctx); err != nil {
				log.Warn("watch refresh failed", "error", err.Error())
			}
		},
	}
	// checking the collector's NetworkPolicy before it reads anything, a policy the cluster doesn't enforce stops it here
	if g, ok := dest.(*agent.Gate); ok {
		if err := waitForPolicy(ctx, g, log); err != nil {
			return err
		}
	}
	if err := a.Init(ctx); err != nil {
		return err
	}
	// checking the agent's permissions before it reads anything, its defined in internal/agent/selfcheck.go
	if err := a.CheckPermissions(ctx); err != nil {
		return err
	}
	if err := w.Start(ctx); err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	w.WaitSynced(ctx)
	if o.metricsAddr != "" {
		srv := &http.Server{Addr: o.metricsAddr, Handler: metricsMux(a), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("metrics", "error", err.Error())
			}
		}()
		defer func() { _ = srv.Close() }()
	}
	log.Info("started", "version", version.Version, "destination", dest.Name(), "settle", o.settle.String(), "interval", o.interval.String(),
		"changeCapture", o.changeCapture, "cloud", o.cloud, "configmaps", string(lim.ConfigMaps),
		"excludeNamespaces", strings.Join(lim.ExcludeNamespaces, ","), "excludeKinds", strings.Join(o.excludeKinds, ","))
	return a.Run(ctx)
}

// limits takes the flags and gives back what each capture leaves out
func limits(o options) (collect.Limits, error) {
	// the agent never reads a Secret, it has no permission on them, and never decodes a Helm release record, its release comes from the record's labels
	l := collect.Limits{NoSecrets: true, NoHelmDecode: true}
	var err error
	// invoking each parser in turn, its defined in pkg/collect/limits.go
	if l.ConfigMaps, err = collect.ParseConfigMapMode(o.configMaps); err != nil {
		return l, fmt.Errorf("--configmaps %w", err)
	}
	if l.ExcludeNamespaces, err = collect.ParseNamespaces(o.excludeNamespaces); err != nil {
		return l, fmt.Errorf("--exclude-namespaces: %w", err)
	}
	if l.ExcludeKinds, err = collect.ParseKinds(o.excludeKinds); err != nil {
		return l, fmt.Errorf("--exclude-kinds: %w", err)
	}
	return l, nil
}

// cloudReader takes the flags and gives back the inline cloud read, nil when --cloud is off
// the Guarded install reads the cloud in its own reader, which comes in the next release, so a collector refuses --cloud
func cloudReader(o options, log *slog.Logger) (*cloudread.Inline, error) {
	if !o.cloud {
		return nil, nil
	}
	switch {
	case o.destination == "gate":
		return nil, errors.New("--cloud: cloud reads in the Guarded install come in the next release; the collector never reads the cloud")
	case o.cloudProvider != cloudread.AWS && o.cloudProvider != cloudread.Azure && o.cloudProvider != cloudread.GCP:
		return nil, errors.New("--cloud needs --cloud-provider aws, azure or gcp")
	case o.cloudTimeout <= 0:
		return nil, errors.New("--cloud-timeout must be more than zero")
	}
	r := &cloudread.Inline{Provider: o.cloudProvider, Timeout: o.cloudTimeout, Env: os.Getenv, Log: log,
		Cluster:   cloudread.Cluster{Name: o.cloudCluster, Location: o.cloudLocation, Project: o.cloudProject, ResourceGroup: o.cloudResourceGroup},
		Namespace: o.namespace, ServiceAccount: os.Getenv("SERVICE_ACCOUNT")}
	// checking if snapshots go to S3, if so the agent's own upload is the one write its identity may hold
	if o.destination == "s3" {
		r.S3 = cloudread.S3Allow{Bucket: o.s3.Bucket, Prefix: o.s3.Prefix}
	}
	return r, nil
}

// metricsMux serves /metrics only
func metricsMux(a *agent.Agent) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/metrics", agent.MetricsHandler(a))
	return mux
}

// destination takes the flags and builds the destination they name
func destination(ctx context.Context, o options, store agent.Store, c *agent.Capturer, buf *agent.Buffer, log *slog.Logger) (agent.Destination, error) {
	switch o.destination {
	case "ingest":
		ingestURL, err := checkIngestURL(o.ingestURL)
		if err != nil {
			return nil, err
		}
		in := &agent.Ingest{URL: ingestURL, TokenFile: o.tokenFile, Store: store, Fingerprint: c.Fingerprint,
			RotateAfter: o.keyRotation, Version: version.Version, Log: log, HasCredential: redact.HasCredential,
			Buffered: func() int { n, _, _ := buf.Stats(); return n }}
		if o.ingestCA != "" {
			pem, err := os.ReadFile(o.ingestCA)
			if err != nil {
				return nil, fmt.Errorf("--ingest-ca-file: %w", err)
			}
			in.RootCAs = x509.NewCertPool()
			if !in.RootCAs.AppendCertsFromPEM(pem) {
				return nil, errors.New("--ingest-ca-file holds no PEM certificate")
			}
		}
		return in, nil
	case "gate":
		return gate(o, log)
	case "dir":
		if o.dir == "" {
			return nil, errors.New("--dir is required with --destination dir")
		}
		return agent.DirDestination{Dir: o.dir}, nil
	case "s3":
		return agent.NewS3(ctx, o.s3)
	}
	if o.destination == "" {
		return nil, errors.New("--destination is required: s3, ingest, dir or gate")
	}
	return nil, fmt.Errorf("--destination %q: use s3, ingest, dir or gate", o.destination)
}

// gate takes the flags and builds the gatekeeper destination, which stops the agent the moment its NetworkPolicy isn't enforced
func gate(o options, log *slog.Logger) (*agent.Gate, error) {
	var g *agent.Gate
	switch {
	case o.gateAddress != "" && o.gateCanary != "":
		g = &agent.Gate{Address: o.gateAddress, Forbidden: append([]string{o.gateCanary}, agent.Nameservers()...), Log: log}
	case o.gateService != "":
		var err error
		if g, err = agent.NewGate(o.gateService, os.Getenv, log); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("--destination gate needs --gate-service, or --gate-address with --gate-canary-address")
	}
	g.TokenFile = o.gateToken
	// the same exit as the permissions check: the reason in the log and the termination message, and a non-zero status
	g.Stop = func(err error) {
		log.Error("stopped", "error", err.Error())
		_ = os.WriteFile(terminationLog, []byte(err.Error()), 0)
		os.Exit(1)
	}
	return g, nil
}

// waitForPolicy checks the collector's NetworkPolicy until the check can tell: it gives back an error when the policy isn't enforced, and waits while the gatekeeper can't be reached, which proves nothing either way
func waitForPolicy(ctx context.Context, g *agent.Gate, log *slog.Logger) error {
	for {
		err := g.CheckPolicy(ctx)
		if err == nil {
			log.Info("the collector's NetworkPolicy is enforced", "gatekeeper", g.Address, "blocked", strings.Join(g.Forbidden, ","))
			return nil
		}
		if errors.Is(err, agent.ErrPolicyNotEnforced) || ctx.Err() != nil {
			return err
		}
		log.Warn("waiting for the gatekeeper before reading anything", "error", err.Error())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// checkIngestURL takes --ingest-url and gives back the base URL, refusing anything but https:// with a host and no user or password
// a password in it would be logged with the destination's name
func checkIngestURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("--ingest-url must be an https:// URL with a host, with --destination ingest")
	}
	if u.User != nil {
		return "", errors.New("--ingest-url must not hold a user or password, the agent authenticates with its enrollment token and certificate")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("--ingest-url must be a base URL, with no query or fragment")
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}

// restConfig gives back the pod's in-cluster config, or the kubeconfig's when one is given
func restConfig(kubeconfig, kubeContext string) (*rest.Config, error) {
	if kubeconfig != "" {
		return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig},
			&clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	}
	return rest.InClusterConfig()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
