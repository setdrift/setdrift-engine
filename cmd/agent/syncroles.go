// the sync-roles command, the chart's role syncer: one run writes the agent's ClusterRole for custom resources, inside the admission policy that bounds it

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/pflag"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	admissionv1client "k8s.io/client-go/kubernetes/typed/admissionregistration/v1"
	rbacv1 "k8s.io/client-go/kubernetes/typed/rbac/v1"
	"k8s.io/client-go/rest"

	"setdrift.io/setdrift-engine/internal/rolesync"
	"setdrift.io/setdrift-engine/internal/version"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// syncTimeout bounds one run, the CronJob's own deadline is longer
const syncTimeout = 2 * time.Minute

// syncRolesMain takes the arguments after sync-roles, runs one sync, or the removal with --remove, and gives back the exit status
// a run that writes nothing because the admission policy isn't in force exits 1, so the Job shows failed
func syncRolesMain(args []string) int {
	var s rolesync.Syncer
	var kubeconfig, kubeContext string
	var remove bool
	var extra []string
	fs := pflag.NewFlagSet("setdrift-agent sync-roles", pflag.ContinueOnError)
	fs.StringVar(&s.Names.Release, "release", "", "The Helm release, whose name the agent's ServiceAccount, its roles and the admission policy take; required")
	fs.StringVar(&s.Names.Namespace, "namespace", os.Getenv("POD_NAMESPACE"), "The release's namespace (default: the pod's namespace)")
	fs.BoolVar(&s.CRDGroups, "custom-resource-groups", true, "Write a rule for every CRD group, rbac.customResourceGroups; false writes only --extra-api-resources")
	fs.StringSliceVar(&extra, "extra-api-resources", nil, "More resources to write, rbac.extraApiResources, each as group/resource, like usage.acme.example.com/usages; comma-separated")
	fs.BoolVar(&remove, "remove", false, "Delete the role instead, as the chart's uninstall hook does")
	fs.StringVar(&kubeconfig, "kubeconfig", "", "Kubeconfig to use outside a cluster; in a pod it uses its ServiceAccount")
	fs.StringVar(&kubeContext, "context", "", "Kubeconfig context to use with --kubeconfig")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0
		}
		return 2
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	var err error
	if s.Extra, err = rolesync.ParseResources(extra); err != nil {
		log.Error("stopped", "error", "--extra-api-resources: "+redact.Scrub(err))
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	s.Log = log
	// invoking syncRoles for the run itself, its defined below
	if err := syncRoles(ctx, &s, kubeconfig, kubeContext, remove); err != nil {
		text := redact.Scrub(err)
		log.Error("stopped", "error", text)
		_ = os.WriteFile(terminationLog, []byte(text), 0)
		return 1
	}
	return 0
}

// syncRoles builds the clients and runs the sync or the removal
func syncRoles(ctx context.Context, s *rolesync.Syncer, kubeconfig, kubeContext string, remove bool) error {
	if err := s.Names.Validate(); err != nil {
		return fmt.Errorf("--release and --namespace: %w", err)
	}
	cfg, err := restConfig(kubeconfig, kubeContext)
	if err != nil {
		return err
	}
	cfg.QPS, cfg.Burst = 10, 20
	cfg.UserAgent = "setdrift-agent-sync-roles/" + version.Version
	cfg.WarningHandler = rest.NoWarnings{}
	if s.RBAC, err = rbacv1.NewForConfig(cfg); err != nil {
		return err
	}
	if remove {
		return s.Remove(ctx)
	}
	if s.Admission, err = admissionv1client.NewForConfig(cfg); err != nil {
		return err
	}
	if s.Dynamic, err = dynamic.NewForConfig(cfg); err != nil {
		return err
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return err
	}
	s.OpenAPI = disc.RESTClient()
	_, err = s.Run(ctx)
	return err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
