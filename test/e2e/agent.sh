#!/usr/bin/env bash
# holds the agent step of the GKE e2e run, sourced by gke.sh when E2E_AGENT=1
# it builds linux/amd64 images of the agent, from this checkout, and of a stand-in ingest, from E2E_AGENT_INGEST, and pushes them to a
# temporary Artifact Registry repository, then installs both in the test cluster, enrolls the agent with a one-time token and checks
# that it enrolled, that at least two signed snapshots were stored, and that ingest refuses a tampered body and a wrong signature
#
#   E2E_AGENT=1 E2E_AGENT_INGEST=<dir> GCP_PROJECT=<project> test/e2e/gke.sh
#
# E2E_AGENT_INGEST names the source directory of the stand-in ingest: its Dockerfile, its go.mod, its Helm chart in deploy/chart
# the token goes from the stand-in's admin API straight into a Secret, never to a file, a log or the screen
# needs docker with buildx, helm and docker-credential-gcloud, the build cross-compiles so no emulation is needed
#
# the caller sets project, zone, name, context and work, and sources cloud-run.sh first for say and check
# shellcheck disable=SC2154 # those are set by the caller

agent_ingest=${E2E_AGENT_INGEST:-}
agent_tag=e2e
# the Artifact Registry repository, empty until agent_images makes it, so agent_cleanup can tell if theres one to delete
agent_repo=""
agent_registry=""
agent_pf=""
agent_fns=setdrift-facade
agent_ans=setdrift-agent

# adocker runs docker with a config of the run's own, which signs in to Artifact Registry through gcloud's helper
# so nothing is added to the docker config of the machine and no token is stored
adocker() { DOCKER_CONFIG=$work/docker DOCKER_HOST=$agent_docker_host docker "$@"; }

# agent_images takes the settings of the run and builds and pushes both images, before the cluster is made, so a broken build costs nothing
agent_images() {
  # checking if the stand-in ingest and the agent are there to build, if not the run stops before creating anything
  [[ -n $agent_ingest && -f $agent_ingest/Dockerfile && -f $agent_ingest/deploy/chart/Chart.yaml ]] ||
    { say "set E2E_AGENT_INGEST to the stand-in ingest's directory, with its Dockerfile and deploy/chart"; return 1; }
  [[ -d $e2e_root/cmd/agent && -f $e2e_root/deploy/agent/Dockerfile ]] || { say "this checkout has no agent to test"; return 1; }
  type -P helm >/dev/null || { say "install helm"; return 1; }
  # checking if gcloud's docker helper is missing from PATH, if so the bin folder of the SDK is added
  if ! command -v docker-credential-gcloud >/dev/null; then
    PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH
    export PATH
  fi
  command -v docker-credential-gcloud >/dev/null || { say "docker-credential-gcloud is missing: gcloud components install docker-credential-gcloud"; return 1; }
  agent_docker_host=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
  docker info >/dev/null 2>&1 || { say "docker isn't running, start it"; return 1; }

  local region host ctx stage
  region=${zone%-*}
  host=$region-docker.pkg.dev
  mkdir -p "$work/docker" "$work/agent"
  # the buildx plugin from the machine's docker config, and gcloud as the helper for the registry's host
  [[ -d $HOME/.docker/cli-plugins ]] && ln -s "$HOME/.docker/cli-plugins" "$work/docker/cli-plugins"
  printf '{"credHelpers": {"%s": "gcloud"}}\n' "$host" >"$work/docker/config.json"

  gcloud services enable artifactregistry.googleapis.com --project "$project" >/dev/null
  agent_repo=setdrift-e2e-agent-$(date +%H%M%S)
  say "agent: creating Artifact Registry repository $agent_repo, deleted when the run ends"
  gcloud artifacts repositories create "$agent_repo" --project "$project" --location "$region" \
    --repository-format docker --labels setdrift-e2e=true --quiet >/dev/null 2>&1 ||
    { agent_repo=""; say "agent: couldn't create the repository"; return 1; }
  agent_registry=$host/$project/$agent_repo

  say "agent: building the agent image for linux/amd64"
  # cross-compiling the agent as GoReleaser does, into the layout deploy/agent/Dockerfile copies from
  ctx=$work/agent/image
  mkdir -p "$ctx/linux/amd64"
  (cd "$e2e_root" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
    -ldflags "-s -w -X setdrift.io/setdrift-engine/internal/version.Version=$(git describe --tags --always --dirty)" \
    -o "$ctx/linux/amd64/setdrift-agent" ./cmd/agent)
  cp "$e2e_root"/{LICENSE,NOTICE,THIRD_PARTY_NOTICES} "$ctx/"
  adocker build -q --platform linux/amd64 -f "$e2e_root/deploy/agent/Dockerfile" -t "$agent_registry/agent:$agent_tag" "$ctx" >/dev/null

  say "agent: building the stand-in ingest image for linux/amd64"
  # its go.mod replaces the engine with a local path, so a copy points it at this checkout and vendors it
  stage=$work/agent/ingest
  mkdir -p "$stage"
  rsync -a --exclude deploy --exclude test --exclude vendor "$agent_ingest/" "$stage/"
  (cd "$stage" && go mod edit -replace "setdrift.io/setdrift-engine=$e2e_root" && { go mod vendor 2>/dev/null || { go mod tidy && go mod vendor; }; })
  adocker build -q --platform linux/amd64 -t "$agent_registry/ingest:$agent_tag" "$stage" >/dev/null

  say "agent: pushing both images to $agent_repo"
  adocker push -q "$agent_registry/agent:$agent_tag" >/dev/null
  adocker push -q "$agent_registry/ingest:$agent_tag" >/dev/null
}

# agent_api takes an admin API path and a python expression over its JSON, named d, with the environment as E
agent_api() { curl -fsS "$agent_admin$1" | python3 -I -c "import json,sys,os; E=os.environ; d=json.load(sys.stdin); $2"; }

# agent_wait takes a timeout in seconds and a command, and retries the command every 5 seconds until it succeeds or the time is up
agent_wait() {
  local end=$((SECONDS + $1))
  shift
  while ((SECONDS < end)); do
    "$@" >/dev/null 2>&1 && return 0
    sleep 5
  done
  return 1
}

# agent_pf_stop stops the port-forward to the admin API, if one runs
agent_pf_stop() {
  [[ -n $agent_pf ]] || return 0
  kill "$agent_pf" 2>/dev/null || true
  wait "$agent_pf" 2>/dev/null || true
  agent_pf=""
}

# agent_admin_up starts the port-forward to the admin API if none runs, its stderr kept in the run's work dir, and checks /healthz
agent_admin_up() {
  if [[ -z $agent_pf ]] || ! kill -0 "$agent_pf" 2>/dev/null; then
    # command, so $! is kubectl itself, which agent_pf_stop stops, and no deadline cuts a forward the checks still use
    command kubectl --context "$context" -n "$agent_fns" port-forward svc/setdrift-facade-admin "$port:8080" >/dev/null 2>>"$work/agent/port-forward.log" &
    agent_pf=$!
    sleep 2
  fi
  curl -fs "$agent_admin/healthz"
}

# agent_explain prints the stand-in's pods, its last log lines and the port-forward's errors, when the admin API doesn't answer
agent_explain() {
  {
    kubectl --context "$context" -n "$agent_fns" get pods -o wide || true
    kubectl --context "$context" -n "$agent_fns" logs deploy/setdrift-facade --tail 20 || true
    echo "port-forward, last lines of $work/agent/port-forward.log:"
    tail -n 10 "$work/agent/port-forward.log" 2>/dev/null || true
  } 2>&1 | sed 's/^/    /' >&2
}

# agent_down uninstalls the agent and the stand-in and deletes their namespaces, the agent's key Secret with them
agent_down() {
  say "agent: uninstalling the agent and the stand-in ingest"
  agent_pf_stop
  kubectl --context "$context" -n default delete configmap setdrift-e2e-agent-edit --ignore-not-found >/dev/null 2>&1
  helm --kube-context "$context" -n "$agent_ans" uninstall setdrift-agent --wait >/dev/null 2>&1
  # anything the uninstall left in the agent's namespace, before the namespace goes, see footprint.sh leftovers
  ! declare -F footprint_leftovers >/dev/null || footprint_leftovers namespace "$agent_ans"
  helm --kube-context "$context" -n "$agent_fns" uninstall setdrift-facade --wait >/dev/null 2>&1
  kubectl --context "$context" delete namespace "$agent_ans" "$agent_fns" --ignore-not-found --timeout 180s >/dev/null 2>&1
  local rc=0
  check "agent: both uninstalled, their namespaces gone" \
    e2e_none_left '' kubectl --context "$context" get namespace "$agent_ans" "$agent_fns" --ignore-not-found -o name || rc=1
  # anything of the agent's still on the cluster, the namespace itself included; the namespaces' check is still what agent_down gives back
  ! declare -F footprint_leftovers >/dev/null || footprint_leftovers cluster "$agent_ans"
  return "$rc"
}

# agent_run takes the settings of the run, installs the stand-in and the agent, checks them and uninstalls both
# gke.sh calls it as agent_run || true, so a broken step is counted as a failed check and the rest of the run goes on
agent_run() {
  local values=$work/agent/values.yaml port fp
  mkdir -p "$work/agent"
  say "agent: installing the stand-in ingest"
  helm --kube-context "$context" install setdrift-facade "$agent_ingest/deploy/chart" -n "$agent_fns" --create-namespace \
    --set image.repository="$agent_registry/ingest" --set image.tag="$agent_tag" --wait --timeout 5m >/dev/null ||
    { check "agent: the stand-in ingest runs" false; agent_down; return 1; }

  # the admin API through a port-forward, cluster-internal otherwise
  # on a new GKE cluster the port-forward can fail until konnectivity-agent connects, so a port-forward that exits is started again
  port=$((18000 + RANDOM % 1000))
  agent_admin=http://localhost:$port
  agent_wait 120 agent_admin_up || {
    check "agent: the stand-in's admin API answers" false
    agent_explain
    agent_down
    return 1
  }

  # the CA of the stand-in, a certificate and no secret, for the agent's values and the tamper Job
  curl -fsS "$agent_admin/admin/ca" >"$work/agent/ca.crt" || { check "agent: the stand-in gave its CA" false; agent_down; return 1; }
  kubectl --context "$context" -n "$agent_fns" create configmap setdrift-facade-info --from-file=ca.crt="$work/agent/ca.crt" >/dev/null

  # minting a one-time token straight into the Secret the chart reads, never printed or written to a file
  kubectl --context "$context" create namespace "$agent_ans" >/dev/null
  curl -fsS -XPOST "$agent_admin/admin/tokens" | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["token"])' |
    kubectl --context "$context" -n "$agent_ans" create secret generic setdrift-agent-enrollment --from-file=token=/dev/stdin >/dev/null ||
    { check "agent: a token was minted into the enrollment Secret" false; agent_down; return 1; }

  # a short settle and interval, so two snapshots come within minutes
  {
    echo "clusterName: $name"
    echo "image: {repository: $agent_registry/agent, tag: $agent_tag, pullPolicy: IfNotPresent}"
    echo "capture: {settle: 10s, interval: 2m}"
    echo "health: {interval: 30s}"
    echo "ingest:"
    echo "  url: https://setdrift-facade.$agent_fns.svc:8443"
    echo "  caBundle: |"
    sed 's/^/    /' "$work/agent/ca.crt"
  } >"$values"
  say "agent: installing the agent chart from this checkout"
  helm --kube-context "$context" install setdrift-agent "$e2e_root/charts/setdrift-agent" -n "$agent_ans" -f "$e2e_capped_values" -f "$values" --set destination.type=ingest --wait --timeout 4m >/dev/null ||
    { check "agent: the agent runs" false; kubectl --context "$context" -n "$agent_ans" logs deploy/setdrift-agent --tail 30 >&2 || true; agent_down; return 1; }
  # the footprint's inventory with the agent installed, see footprint.sh
  footprint_mark after-install

  # the cluster's fingerprint, the UID of kube-system, as the agent reports it when it enrolls
  fp=$(kubectl --context "$context" get namespace kube-system -o jsonpath='{.metadata.uid}')
  export AGENT_FP=$fp
  # shellcheck disable=SC2329 # run through agent_wait and check
  agent_enrolled() { agent_api /admin/clusters 'sys.exit(0 if any(c["fingerprint"]==E["AGENT_FP"] and not c["revoked"] for c in d) else 1)'; }
  agent_wait 240 agent_enrolled
  check "agent: enrolled with the one-time token" agent_enrolled
  if ! agent_enrolled >/dev/null 2>&1; then
    kubectl --context "$context" -n "$agent_ans" logs deploy/setdrift-agent --tail 30 >&2 || true
    agent_down
    return 0
  fi
  AGENT_CID=$(agent_api /admin/clusters 'c=sorted([c for c in d if c["fingerprint"]==E["AGENT_FP"] and not c["revoked"]], key=lambda c: c["enrolled_at"]); print(c[-1]["cluster_id"])')
  export AGENT_CID
  say "agent: enrolled as $AGENT_CID, agent $(agent_api /admin/clusters 'print(next(c["agent_version"] for c in d if c["cluster_id"]==E["AGENT_CID"]))')"

  # an edit after the first snapshot, so the second comes on change and not only on the interval
  # shellcheck disable=SC2329 # run through agent_wait and check
  agent_snaps() { agent_api "/admin/snapshots?cluster=$AGENT_CID" "sys.exit(0 if len(d) >= $1 else 1)"; }
  agent_wait 240 agent_snaps 1 &&
    kubectl --context "$context" -n default create configmap setdrift-e2e-agent-edit --from-literal=at="$(date +%s)" >/dev/null
  agent_wait 300 agent_snaps 2
  check "agent: at least two snapshots stored" agent_snaps 2
  say "agent: $(agent_api "/admin/snapshots?cluster=$AGENT_CID" 'print(len(d), "snapshots; newest seq", d[-1]["sequence"], d[-1]["schema_version"], d[-1]["objects"], "objects") if d else print("no snapshots")')"

  # the stand-in stores a snapshot only once its Ed25519 signature verifies with the key in the agent's certificate, and refuses it otherwise
  check "agent: ingest refused none of its snapshots, each signature verified" \
    test "$(agent_api "/admin/refusals?cluster=$AGENT_CID" 'print(len(d))')" = 0

  # as acceptance.sh does: a throwaway key enrolled with its own token sends a tampered body and a wrong signature, which must be refused
  curl -fsS -XPOST "$agent_admin/admin/tokens" | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin)["token"])' |
    kubectl --context "$context" -n "$agent_fns" create secret generic setdrift-facade-tamper-token --from-file=token=/dev/stdin >/dev/null
  # shellcheck disable=SC2329 # run through check
  agent_tamper_done() { kubectl --context "$context" -n "$agent_fns" wait --for=condition=complete job/setdrift-facade-tamper --timeout=180s >/dev/null 2>&1; }
  kubectl --context "$context" apply -f - >/dev/null <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: setdrift-facade-tamper
  namespace: $agent_fns
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      securityContext: {runAsNonRoot: true, runAsUser: 65532}
      containers:
        - name: tamper
          image: $agent_registry/ingest:$agent_tag
          resources: {requests: {cpu: 100m, memory: 64Mi}, limits: {cpu: 100m, memory: 64Mi}}
          args: [tamper, --url=https://setdrift-facade.$agent_fns.svc:8443, --ca=/info/ca.crt, --token-file=/token/token, --admin=http://setdrift-facade-admin.$agent_fns.svc:8080]
          volumeMounts:
            - {name: info, mountPath: /info}
            - {name: token, mountPath: /token}
      volumes:
        - name: info
          configMap: {name: setdrift-facade-info}
        - name: token
          secret: {secretName: setdrift-facade-tamper-token}
EOF
  check "agent: a tampered body and a wrong signature are refused" agent_tamper_done
  kubectl --context "$context" -n "$agent_fns" logs job/setdrift-facade-tamper 2>/dev/null | sed 's/^/    /' >&2 || true

  agent_down
}

# agent_cleanup stops the port-forward and deletes the Artifact Registry repository and its images, called by the cleanup of gke.sh
agent_cleanup() {
  agent_pf_stop
  [[ -n $agent_repo ]] || return 0
  say "deleting Artifact Registry repository $agent_repo"
  gcloud artifacts repositories delete "$agent_repo" --project "$project" --location "${zone%-*}" --quiet >/dev/null 2>&1 || true
  # checking if the repository is still listed, if so the run warns with the command to delete it
  # a list that works and leaves it out is gone, since Artifact Registry's not found doesnt name the repository, a list that fails isnt
  local rc=0 repos
  repos=$(e2e_read '' gcloud artifacts repositories list --project "$project" --location "${zone%-*}" --format='value(name)') || rc=1
  if ((rc == 0)) && ! grep -qE "(^|/)$agent_repo\$" <<<"$repos"; then rc=3; fi
  case $rc in
    3) return 0 ;;
    0) say "WARNING: $agent_repo still exists, delete it: gcloud artifacts repositories delete $agent_repo --location ${zone%-*} --project $project" ;;
    *) say "WARNING: couldn't read $agent_repo, it may be left and billing: gcloud artifacts repositories describe $agent_repo --location ${zone%-*} --project $project" ;;
  esac
  return 1
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
