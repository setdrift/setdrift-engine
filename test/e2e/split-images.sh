#!/usr/bin/env bash
# holds the images a cloud Guarded install (topology=split) e2e runs, sourced by split-steps.sh and split-cloud.sh
# the agent and the gatekeeper are built from this checkout, the pair the chart in this checkout ships with at the tag,
# so a run never tests the chart beside an older agent, which has no role syncer, or a gatekeeper of another commit
#
# split_images_build builds both images into the local docker, before any cluster is made, so a broken build costs nothing
# split_images_push takes the distribution and pushes them to a registry of the run's own, made in the cloud under test, which the nodes pull from
# with their own identity: an Artifact Registry repository (gke), an Azure Container Registry with AcrPull for the cluster's kubelet identity (aks),
# ECR repositories the Auto Mode node role reads with AmazonEC2ContainerRegistryPullOnly (eks), then sets split_agent and split_gatekeeper to repository@digest
# split_images_probe pulls both on the cluster's nodes once, split_images_cleanup deletes the registry, on aks the AcrPull assignment first, however the run ends
#
# docker signs in through a credential helper of the run's own, which asks the cloud's CLI for a short token on each request,
# so no registry token is written to a file, a docker config or the screen
# the caller sets e2e_root, context and run, and for the push account, rg, name and tags (aks), project and zone (gke), E2E_REGION (eks)
# SPLIT_ARCH is the architecture of the images, amd64 by default; SPLIT_BUILDX names a docker-buildx binary when docker has no buildx plugin
# shellcheck disable=SC2154 # those are set by the caller

split_images_arch=${SPLIT_ARCH:-amd64}
# what the run made, empty until split_images_push makes it, so split_images_cleanup can tell if there's something to delete
split_images_registry=""
split_images_acr_id=""
split_images_assignment=""
split_images_ecr_repo=""
split_images_ar_repo=""
split_images_bx=()
split_agent=""
split_gatekeeper=""

# split_images_tag prints the tag of this checkout's images: the chart's appVersion, then e2e and the commit, dirty when tracked files changed,
# so the gatekeeper's tag reads as a build of the chart's version, as split.sh tags it
split_images_tag() {
  local app sha
  app=$(awk '$1 == "appVersion:" {print $2}' "$e2e_root/charts/setdrift-agent/Chart.yaml")
  sha=$(git -C "$e2e_root" rev-parse --short=12 HEAD) || return 1
  [[ -z $(git -C "$e2e_root" status --porcelain --untracked-files=no) ]] || sha=$sha.dirty
  echo "$app-e2e.$sha"
}

# split_images_local takes agent or gatekeeper and prints the local name of its image
split_images_local() { echo "setdrift-split-cloud/$1:$(split_images_tag)"; }

# split_images_builder sets split_images_bx to the command that builds an image for linux/SPLIT_ARCH: docker buildx, from the machine's plugins
# or SPLIT_BUILDX, which builds for another architecture than the machine's with no emulation since the Dockerfiles only copy;
# without buildx docker build, which builds only for the machine's own architecture
split_images_builder() {
  local own
  split_images_host=$(docker context inspect --format '{{.Endpoints.docker.Host}}') || { say "split: couldn't read docker's context"; return 1; }
  own=$(DOCKER_HOST=$split_images_host docker version -f '{{.Server.Arch}}' 2>/dev/null) || { say "split: docker isn't running, start it"; return 1; }
  if DOCKER_HOST=$split_images_host docker buildx version >/dev/null 2>&1; then
    split_images_bx=(docker buildx build --load)
  elif [[ -n ${SPLIT_BUILDX:-} && -x ${SPLIT_BUILDX:-} ]]; then
    split_images_bxdir=$(mktemp -d)
    mkdir -p "$split_images_bxdir/cli-plugins"
    ln -s "$SPLIT_BUILDX" "$split_images_bxdir/cli-plugins/docker-buildx"
    echo '{}' >"$split_images_bxdir/config.json"
    split_images_bx=(env "DOCKER_CONFIG=$split_images_bxdir" docker buildx build --load)
  elif [[ $own == "$split_images_arch" ]]; then
    split_images_bx=(docker build)
  else
    say "split: docker here builds only linux/$own images without buildx; install the buildx plugin, or set SPLIT_BUILDX to a docker-buildx binary"
    return 1
  fi
}

# split_images_build builds the agent and the gatekeeper from this checkout for linux/SPLIT_ARCH, as split.sh does for kind,
# cross-compiled, so the build needs no emulation
split_images_build() {
  local bin ctx dir
  [[ -f $e2e_root/deploy/agent/Dockerfile && -f $e2e_root/deploy/gatekeeper/Dockerfile ]] || { say "split: this checkout has no agent or gatekeeper to build"; return 1; }
  split_images_builder || return 1
  dir=$(mktemp -d)
  say "split: building the agent and the gatekeeper of this checkout for linux/$split_images_arch"
  for bin in agent gatekeeper; do
    ctx=$dir/$bin
    mkdir -p "$ctx/linux/$split_images_arch"
    (cd "$e2e_root" && CGO_ENABLED=0 GOOS=linux GOARCH=$split_images_arch go build -trimpath \
      -ldflags "-s -w -X setdrift.io/setdrift-engine/internal/version.Version=v0.0.0-e2e" -o "$ctx/linux/$split_images_arch/setdrift-$bin" ./cmd/$bin) ||
      { rm -rf "$dir" "${split_images_bxdir:-}"; say "split: building $bin failed"; return 1; }
    cp "$e2e_root"/{LICENSE,NOTICE,THIRD_PARTY_NOTICES} "$ctx/"
    DOCKER_HOST=$split_images_host "${split_images_bx[@]}" -q --platform "linux/$split_images_arch" --build-arg "TARGETPLATFORM=linux/$split_images_arch" \
      -f "$e2e_root/deploy/$bin/Dockerfile" -t "$(split_images_local $bin)" "$ctx" >/dev/null ||
      { rm -rf "$dir" "${split_images_bxdir:-}"; say "split: building the $bin image failed"; return 1; }
  done
  rm -rf "$dir" "${split_images_bxdir:-}"
}

# split_images_helper takes a name, a user and the command that prints a registry token, and writes docker-credential-<name> into the run's bin folder,
# which docker runs for each request and which prints the token to docker alone; it answers get and ignores store and erase, so a token is never kept
split_images_helper() {
  local helper=$split_images_dir/bin/docker-credential-$1 user=$2
  shift 2
  mkdir -p "$split_images_dir/bin"
  {
    echo '#!/usr/bin/env bash'
    echo 'set -euo pipefail'
    echo 'case ${1:-} in'
    echo '  get)'
    echo '    read -r server'
    printf '    token=$(%s)\n' "$*"
    printf '    jq -cn --arg s "$server" --arg u %q --arg t "$token" '\''{ServerURL: $s, Username: $u, Secret: $t}'\''\n' "$user"
    echo '    ;;'
    echo '  store | erase) cat >/dev/null ;;'
    echo '  list) echo "{}" ;;'
    echo '  *) exit 1 ;;'
    echo 'esac'
  } >"$helper"
  chmod 700 "$helper"
}

# split_images_docker runs docker with a config of the run's own, which names only the registry's credential helper, so the machine's docker config stays as it was
split_images_docker() { DOCKER_CONFIG=$split_images_dir/docker PATH=$split_images_dir/bin:$PATH DOCKER_HOST=$split_images_host docker "$@"; }

# split_images_config takes the registry's host and the helper's name, and writes the run's docker config
split_images_config() {
  mkdir -p "$split_images_dir/docker"
  jq -n --arg h "$1" --arg n "$2" '{credHelpers: {($h): $n}}' >"$split_images_dir/docker/config.json"
}

# split_images_send takes the repository to push to, tags and pushes both images there and sets split_agent and split_gatekeeper to repository@digest,
# the digest the registry answered with, so what runs is what was pushed
split_images_send() {
  local repo=$1 bin out digest tag
  tag=$(split_images_tag)
  for bin in agent gatekeeper; do
    split_images_docker tag "$(split_images_local $bin)" "$repo/$bin:$tag"
    out=$(split_images_docker push "$repo/$bin:$tag" 2>&1) || { printf '%s\n' "$out" | tail -n 5 >&2; say "split: pushing the $bin image failed"; return 1; }
    digest=$(grep -oE 'digest: sha256:[0-9a-f]{64}' <<<"$out" | tail -1 | cut -d' ' -f2)
    [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || { say "split: the registry gave no digest for the $bin image"; return 1; }
    if [[ $bin == agent ]]; then split_agent=$repo/agent@$digest; else split_gatekeeper=$repo/gatekeeper@$digest; fi
  done
  say "split: the agent is $split_agent, the gatekeeper $split_gatekeeper"
}

# split_images_push takes eks, aks or gke, makes the run's registry, pushes both images and lets the cluster's nodes pull them
split_images_push() {
  local host acct region helper bin
  split_images_dir=$(mktemp -d)
  split_images_host=$(docker context inspect --format '{{.Endpoints.docker.Host}}') || { say "split: couldn't read docker's context"; return 1; }
  # the images split-cloud.sh built before the cluster was made, built here when they're missing
  split_images_docker image inspect "$(split_images_local agent)" "$(split_images_local gatekeeper)" >/dev/null 2>&1 || split_images_build || return 1
  case $1 in
    gke)
      region=${zone%-*}
      host=$region-docker.pkg.dev
      # gcloud's own helper, as agent.sh signs in, from PATH or the SDK's bin folder
      helper=$(command -v docker-credential-gcloud || true)
      [[ -n $helper ]] || helper=$(gcloud info --format='value(installation.sdk_root)')/bin/docker-credential-gcloud
      [[ -x $helper ]] || { say "split: docker-credential-gcloud is missing: gcloud components install docker-credential-gcloud"; return 1; }
      mkdir -p "$split_images_dir/bin"
      ln -s "$helper" "$split_images_dir/bin/docker-credential-gcloud"
      split_images_config "$host" gcloud
      split_images_ar_repo=setdrift-e2e-split-$run
      say "split: creating Artifact Registry repository $split_images_ar_repo, deleted when the run ends"
      retry gcloud 300 -- gcloud artifacts repositories create "$split_images_ar_repo" --project "$project" --location "$region" \
        --repository-format docker --labels setdrift-e2e=true --quiet >/dev/null || { split_images_ar_repo=""; say "split: couldn't create the repository"; return 1; }
      split_images_registry=$host/$project/$split_images_ar_repo
      ;;
    aks)
      # an ACR name is 5 to 50 letters and digits, unique in Azure, so it's the run's id
      host=sde2e$run.azurecr.io
      split_images_helper sdacr 00000000-0000-0000-0000-000000000000 \
        "az acr login --subscription $(printf %q "$account") --name $(printf %q "sde2e$run") --expose-token --query accessToken -o tsv 2>/dev/null"
      split_images_config "$host" sdacr
      say "split: creating Azure Container Registry sde2e$run in $rg, deleted when the run ends"
      split_images_acr_id=$(retry az 300 -- az acr create --subscription "$account" -g "$rg" -n "sde2e$run" --sku Basic \
        --admin-enabled false --tags "${tags[@]}" --query id -o tsv) && [[ -n $split_images_acr_id ]] ||
        { say "split: couldn't create the registry"; return 1; }
      split_images_registry=$host
      ;;
    eks)
      region=${E2E_REGION:-${AWS_REGION:-us-east-2}}
      acct=$(aws sts get-caller-identity --query Account --output text) || { say "split: couldn't read the AWS account"; return 1; }
      host=$acct.dkr.ecr.$region.amazonaws.com
      split_images_helper sdecr AWS "aws ecr get-login-password --region $(printf %q "$region")"
      split_images_config "$host" sdecr
      split_images_ecr_repo=setdrift-e2e-split-$run
      say "split: creating ECR repositories $split_images_ecr_repo/agent and /gatekeeper, deleted when the run ends"
      for bin in agent gatekeeper; do
        aws ecr create-repository --region "$region" --repository-name "$split_images_ecr_repo/$bin" --tags Key=setdrift-e2e,Value=true >/dev/null ||
          { say "split: couldn't create the ECR repository $split_images_ecr_repo/$bin"; return 1; }
      done
      split_images_registry=$host/$split_images_ecr_repo
      ;;
    *) say "split: no registry for $1"; return 1 ;;
  esac
  split_images_send "$split_images_registry" || return 1
  [[ $1 != aks ]] || split_images_grant
}

# split_images_grant gives the AKS cluster's kubelet identity AcrPull on the run's registry, recorded so the cleanup deletes it before the registry
split_images_grant() {
  local kubelet
  kubelet=$(retry az 120 -- az aks show --subscription "$account" -g "$rg" -n "$name" --query identityProfile.kubeletidentity.objectId -o tsv) && [[ -n $kubelet ]] ||
    { say "split: couldn't read the cluster's kubelet identity"; return 1; }
  split_images_assignment=$(retry az 300 -- az role assignment create --subscription "$account" --assignee-object-id "$kubelet" \
    --assignee-principal-type ServicePrincipal --role AcrPull --scope "$split_images_acr_id" --query id -o tsv) && [[ -n $split_images_assignment ]] ||
    { say "split: couldn't give the kubelet identity AcrPull on the registry"; return 1; }
}

# split_images_pulled takes a namespace and tells if the probe pod's two containers both have an image, a probe that can't be read hasn't
split_images_pulled() {
  [ "$(kubectl --context "$context" --request-timeout=60s -n "$1" get pod split-pull -o json | jq '[.status.containerStatuses[]? | select(.imageID != "")] | length')" = 2 ]
}

# split_images_probe takes a namespace and runs a pod of both images there until each is pulled, so a node that can't pull fails here, by name,
# not as a gatekeeper that never gets ready; a new AcrPull assignment takes minutes to reach the nodes, so the pod is made again each minute,
# which starts the kubelet's pull backoff over, up to 7 times
split_images_probe() {
  local ns=$1 try
  for try in 1 2 3 4 5 6 7; do
    kubectl --context "$context" --request-timeout=60s -n "$ns" apply -f - >/dev/null <<YAML || return 1
apiVersion: v1
kind: Pod
metadata: {name: split-pull}
spec:
  restartPolicy: Never
  nodeSelector: {kubernetes.io/arch: $split_images_arch}
  securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
  containers:
    - {name: agent, image: "$split_agent", args: [--version], securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}}
    - {name: gatekeeper, image: "$split_gatekeeper", args: [--version], securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}}
YAML
    if split_until 60 split_images_pulled "$ns"; then
      kubectl --context "$context" --request-timeout=60s -n "$ns" delete pod split-pull --wait=true >/dev/null 2>&1 || true
      return 0
    fi
    say "split: the nodes can't pull both images yet (try $try of 7):"
    kubectl --context "$context" --request-timeout=60s -n "$ns" get pod split-pull \
      -o jsonpath='{range .status.containerStatuses[*]}{.name}: {.state.waiting.reason} {.state.waiting.message}{"\n"}{end}' >&2 || true
    kubectl --context "$context" --request-timeout=60s -n "$ns" delete pod split-pull --wait=true >/dev/null 2>&1 || true
  done
  return 1
}

# split_images_cleanup deletes the run's registry and its images, on aks the AcrPull assignment first, through the run's guard
# it succeeds only when what the run made is gone, or it made nothing
split_images_cleanup() {
  local rc=0 region bin
  [[ -z ${split_images_dir:-} ]] || rm -rf "$split_images_dir"
  if [[ -n $split_images_ar_repo ]]; then
    say "split: deleting Artifact Registry repository $split_images_ar_repo"
    retry gcloud 300 -- gcloud artifacts repositories delete "$split_images_ar_repo" --project "$project" --location "${zone%-*}" --quiet >/dev/null || rc=1
    ((rc == 0)) || say "WARNING: $split_images_ar_repo may be left, delete it: gcloud artifacts repositories delete $split_images_ar_repo --location ${zone%-*} --project $project"
  fi
  if [[ -n $split_images_acr_id ]]; then
    [[ -z $split_images_assignment ]] || deleted role-assignment "$split_images_assignment" || { say "WARNING: role assignment $split_images_assignment was not deleted"; rc=1; }
    deleted resource "$split_images_acr_id" || { say "WARNING: registry $split_images_acr_id was not deleted"; rc=1; }
  fi
  if [[ -n $split_images_ecr_repo ]]; then
    region=${E2E_REGION:-${AWS_REGION:-us-east-2}}
    say "split: deleting ECR repositories $split_images_ecr_repo"
    for bin in agent gatekeeper; do
      e2e_read 'RepositoryNotFoundException' aws ecr delete-repository --region "$region" --repository-name "$split_images_ecr_repo/$bin" --force >/dev/null
      case $? in
        0 | 3) ;;
        *) say "WARNING: $split_images_ecr_repo/$bin may be left, delete it: aws ecr delete-repository --region $region --repository-name $split_images_ecr_repo/$bin --force"; rc=1 ;;
      esac
    done
  fi
  return "$rc"
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
