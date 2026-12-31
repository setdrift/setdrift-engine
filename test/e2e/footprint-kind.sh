#!/usr/bin/env bash
# installs the agent chart from this checkout on kind.sh's cluster, writing to a directory in the pod so nothing leaves it,
# measures its footprint once it has taken a snapshot, uninstalls it and checks nothing of its Jobs or Pods is left
# sourced by kind.sh after its export, so the agent never shows in the export the run checks or restores
#
# the caller sources cloud-run.sh and footprint-watch.sh first, and sets name, context, work, e2e_keep and e2e_root

fpk_ns=setdrift-footprint

# fpk_install builds the agent's image for the nodes, loads it and installs the chart, naming TARGETPLATFORM for a docker without BuildKit, which doesnt set it
fpk_install() {
  local arch ctx=$work/agent-image
  arch=${kind_platform#linux/}
  mkdir -p "$ctx/linux/$arch"
  (cd "$e2e_root" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$ctx/linux/$arch/setdrift-agent" ./cmd/agent) || return 1
  cp "$e2e_root"/{LICENSE,NOTICE,THIRD_PARTY_NOTICES} "$ctx/"
  docker build -q --platform "$kind_platform" --build-arg "TARGETPLATFORM=$kind_platform" -f "$e2e_root/deploy/agent/Dockerfile" -t "setdrift-agent-e2e:$name" "$ctx" >/dev/null || return 1
  kind load docker-image "setdrift-agent-e2e:$name" --name "$name" >/dev/null || return 1
  helm --kube-context "$context" install setdrift-agent "$e2e_root/charts/setdrift-agent" -n "$fpk_ns" --create-namespace \
    --set image.repository=setdrift-agent-e2e --set "image.tag=$name" --set destination.type=dir \
    --set capture.settle=10s --set capture.interval=1m --wait --timeout 4m >/dev/null
}

# fpk_snapshot succeeds once the agent logged a snapshot
fpk_snapshot() { grep -q '"msg":"snapshot"' <<<"$(kubectl --context "$context" -n "$fpk_ns" logs -l app.kubernetes.io/name=setdrift-agent --tail=-1)"; }

# fpk_gone succeeds when nothing of SetDrift's CronJobs and Jobs is left
fpk_gone() {
  local left
  left=$(LEFTOVERS_GONE=1 fp_cronjob_left -) || return 1
  [[ -z $left ]] || { say "$left"; return 1; }
}

# fpk_run takes nothing, and measures the agent, counting each failed step as a failed check
fpk_run() {
  check "the agent chart installs" fpk_install
  E2E_FOOTPRINT_EVERY=${E2E_FOOTPRINT_EVERY:-10} fp_start
  check "the agent takes a snapshot" e2e_wait_until 240 "the agent's first snapshot" fpk_snapshot
  # a few samples after the snapshot, the kubelet refreshes its stats every 10 to 20 seconds
  sleep "${E2E_FOOTPRINT_SECONDS:-45}"
  check "SetDrift has requests and limits, stays under them and was measured" fp_report
  check "the agent chart uninstalls" helm --kube-context "$context" uninstall setdrift-agent -n "$fpk_ns" --wait --timeout 4m
  check "nothing of SetDrift's Jobs or Pods is left" e2e_wait_until 120 "SetDrift's Jobs and Pods gone" fpk_gone
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
