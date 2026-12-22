#!/usr/bin/env bash
# runs the redactor's three outside gates, which need the network or a set machine, so make test leaves them out
#
#   1. charts, popular charts rendered with their default values, no redaction outside a Secret (TestChartGate, pkg/redact/charts_test.go)
#   2. upstream, gitleaks' rule fixtures generated from its source at a pinned release, the share missed under the floors (TestUpstreamFixtures)
#   3. speed, a synthetic cluster of about 50 MB on one core within the budget (TestSpeedBudget)
#
# nothing it fetches or renders is kept in the repository, and no test prints a value, only rules, objects, paths and counts
#
# usage
#
#   redact-gate.sh [charts] [upstream] [speed]   the gates named, all three when none is
#
# REDACT_GATE_DIR is where it works, a new temporary directory when unset
# SPEED_BUDGET is the speed gate's budget in seconds on one core, 5 by default, half of the agent's 10 seconds at 500m CPU
# helm comes from the PATH for the charts gate, go for the others

set -euo pipefail

# the gitleaks release the upstream fixtures come from and the sha256 of its source archive
# raise both together, the generator runs from that source, so the archive is checked before it runs
GITLEAKS_VERSION=8.30.1
GITLEAKS_SHA256=e90fb266d75837e75894c778bf594ab8e2787f12dce5a62651f21b893eaf9abb

root=$(cd "$(dirname "$0")/.." && pwd)
work=${REDACT_GATE_DIR:-$(mktemp -d)}
mkdir -p "$work"
gates=("$@")
[ ${#gates[@]} -eq 0 ] && gates=(charts upstream speed)

# the charts, a name, a repository and a chart each, with any --set the chart needs to render with its defaults
# the most installed charts on Artifact Hub, plus the ones SetDrift's own docs use
charts=(
  "kube-prometheus-stack https://prometheus-community.github.io/helm-charts kube-prometheus-stack"
  "prometheus https://prometheus-community.github.io/helm-charts prometheus"
  "ingress-nginx https://kubernetes.github.io/ingress-nginx ingress-nginx"
  "cert-manager https://charts.jetstack.io cert-manager --set crds.enabled=true"
  "argo-cd https://argoproj.github.io/argo-helm argo-cd"
  "argo-workflows https://argoproj.github.io/argo-helm argo-workflows"
  "grafana https://grafana.github.io/helm-charts grafana"
  "loki https://grafana.github.io/helm-charts loki --set deploymentMode=SingleBinary --set loki.storage.type=filesystem --set singleBinary.replicas=1 --set loki.commonConfig.replication_factor=1 --set loki.useTestSchema=true --set read.replicas=0 --set write.replicas=0 --set backend.replicas=0"
  "external-dns https://kubernetes-sigs.github.io/external-dns external-dns --set policy=upsert-only"
  "metrics-server https://kubernetes-sigs.github.io/metrics-server metrics-server"
  "aws-load-balancer-controller https://aws.github.io/eks-charts aws-load-balancer-controller --set clusterName=shop"
  "cluster-autoscaler https://kubernetes.github.io/autoscaler cluster-autoscaler --set autoDiscovery.clusterName=shop"
  "external-secrets https://charts.external-secrets.io external-secrets"
  "traefik https://traefik.github.io/charts traefik"
  "velero https://vmware-tanzu.github.io/helm-charts velero"
  "keda https://kedacore.github.io/charts keda"
  "kyverno https://kyverno.github.io/kyverno kyverno"
  "fluent-bit https://fluent.github.io/helm-charts fluent-bit"
  "vault https://helm.releases.hashicorp.com vault"
  "datadog https://helm.datadoghq.com datadog"
  "opentelemetry-collector https://open-telemetry.github.io/opentelemetry-helm-charts opentelemetry-collector --set mode=deployment --set image.repository=otel/opentelemetry-collector-k8s"
)
# charts published only as OCI artifacts, a name and a reference each
oci_charts=(
  "envoy-gateway oci://docker.io/envoyproxy/gateway-helm"
  "redis oci://registry-1.docker.io/bitnamicharts/redis"
  "postgresql oci://registry-1.docker.io/bitnamicharts/postgresql"
)

# renders each chart into $work/charts, failing if any doesnt render, so a chart that moved is fixed here rather than skipped
gate_charts() {
  local out=$work/charts
  rm -rf "$out" && mkdir -p "$out"
  local line name repo chart
  for line in "${charts[@]}"; do
    # shellcheck disable=SC2086 # the --set words are meant to split
    set -- $line
    name=$1 repo=$2 chart=$3
    shift 3
    helm template "$name" "$chart" --repo "$repo" "$@" > "$out/$name.yaml"
  done
  for line in "${oci_charts[@]}"; do
    # shellcheck disable=SC2086
    set -- $line
    helm template "$1" "$2" > "$out/$1.yaml"
  done
  (cd "$root" && SETDRIFT_CHARTS=$out go test ./pkg/redact -run '^TestChartGate$' -count=1 -v)
}

# fetches gitleaks' source, checks it, and runs its config generator with a hook that writes each rule's true positives to a file
# the hook is a file added to its utils package and one line in Validate, the generator checks every fixture there
gate_upstream() {
  local src=$work/gitleaks
  rm -rf "$src" && mkdir -p "$src"
  curl -fsSL -o "$work/gitleaks.tar.gz" "https://github.com/gitleaks/gitleaks/archive/refs/tags/v$GITLEAKS_VERSION.tar.gz"
  echo "$GITLEAKS_SHA256  $work/gitleaks.tar.gz" | shasum -a 256 -c -
  tar xzf "$work/gitleaks.tar.gz" -C "$src" --strip-components 1
  cat > "$src/cmd/generate/config/utils/setdrift_dump.go" <<'GO'
package utils

import (
	"encoding/json"
	"os"

	"github.com/zricethezav/gitleaks/v8/report"
)

// dumpFixture appends one true positive and the secret gitleaks finds in it to the file GITLEAKS_DUMP names
func dumpFixture(rule, line string, findings []report.Finding) {
	p := os.Getenv("GITLEAKS_DUMP")
	if p == "" || len(findings) == 0 {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(map[string]string{"rule": rule, "line": line, "secret": findings[0].Secret})
	_, _ = f.Write(append(b, '\n'))
}
GO
  perl -0pi -e 's/(func Validate\(.*?\n.*?\n.*?\n\tfor _, tp := range truePositives \{\n)/$1\t\tdumpFixture(r.RuleID, tp, d.DetectString(tp))\n/s' "$src/cmd/generate/config/utils/validate.go"
  grep -q dumpFixture "$src/cmd/generate/config/utils/validate.go" || { echo "the gitleaks hook didnt apply, Validate changed" >&2; exit 1; }
  local fixtures=$work/upstream.jsonl
  rm -f "$fixtures"
  # the generator writes its config next, which isnt needed, so its exit is ignored and the fixtures file is checked instead
  (cd "$src/cmd/generate/config" && GITLEAKS_DUMP=$fixtures go run . "$work/gitleaks.toml" >/dev/null 2>&1) || true
  [ -s "$fixtures" ] || { echo "the gitleaks generator wrote no fixtures" >&2; exit 1; }
  (cd "$root" && SETDRIFT_UPSTREAM=$fixtures SETDRIFT_UPSTREAM_REPORT=$work/upstream-report.txt go test ./pkg/redact -run '^TestUpstreamFixtures$' -count=1 -v)
}

# runs the speed budget on one core
gate_speed() {
  (cd "$root" && GOMAXPROCS=1 SETDRIFT_SPEED_BUDGET=${SPEED_BUDGET:-5} go test ./pkg/redact -run '^TestSpeedBudget$' -count=1 -v)
}

for g in "${gates[@]}"; do
  case $g in
    charts) gate_charts ;;
    upstream) gate_upstream ;;
    speed) gate_speed ;;
    *) echo "unknown gate $g, want charts, upstream or speed" >&2; exit 2 ;;
  esac
done

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
