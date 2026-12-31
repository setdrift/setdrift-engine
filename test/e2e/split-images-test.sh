#!/usr/bin/env bash
# tests split-images.sh, the images a cloud split run installs, with no cloud: the agent and gatekeeper built from this checkout,
# pushed to a registry container on this machine and pulled back by the digest the push gave, so the digest is the real registry's;
# the credential helper answering docker with a token it never keeps; each cloud's cleanup, with its CLIs replaced by stubs;
# and that no e2e script pins a released agent beside this checkout's chart
#
#   split-images-test.sh   prints ok or FAILED for each case, and exits 1 when any failed; needs docker with buildx (or SPLIT_BUILDX), go and jq, as a cloud split run does
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
fails=0
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
e2e_root=$(cd "$here/../.." && pwd)
run=1231120000abcd
scratch=$(mktemp -d)
reg=""
cleanup() {
  local rc=$?
  [[ -z $reg ]] || docker rm -f "$reg" >/dev/null 2>&1 || true
  rm -rf "$scratch"
  exit "$rc"
}
trap cleanup EXIT

# shellcheck source=split-images.sh
source "$here/split-images.sh"

# the class: an e2e script that installs this checkout's chart, whose role syncer is on by default, beside a released agent pinned by digest,
# which predates the syncer; a script that pins one turns the syncer off, as footprint-test.sh does to measure the released images
pins=""
for f in "$here"/*.sh; do
  [[ $f != */split-images-test.sh ]] || continue
  grep -qE 'ghcr\.io/setdrift/agent@sha256:[0-9a-f]{64}' "$f" || continue
  grep -q -- 'rbac.syncRoles=false' "$f" || pins="$pins ${f##*/}"
done
expect "no e2e script pins a released agent by digest with the role syncer on${pins:+ (build it from this checkout, as split-images.sh does), found:$pins}" test -z "$pins"

# the tag reads as a build of the chart's appVersion, so the chart can tell the gatekeeper's version
tag=$(split_images_tag)
expect "the tag $tag is the chart's appVersion, e2e and the commit" \
  grep -qE "^v[0-9]+\.[0-9]+\.[0-9]+-e2e\.[0-9a-f]{12}(\.dirty)?$" <<<"$tag"

# the credential helper gives docker the token the CLI prints and keeps nothing; the token is made here, never a real one
split_images_dir=$scratch/helper
token=fake-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
split_images_helper sdtest 00000000-0000-0000-0000-000000000000 "echo $token"
split_images_config registry.example.com sdtest
got=$(echo registry.example.com | "$split_images_dir/bin/docker-credential-sdtest" get)
expect "the helper answers get with the server, the user and the token" \
  test "$(jq -r '[.ServerURL, .Username, .Secret] | join(" ")' <<<"$got")" = "registry.example.com 00000000-0000-0000-0000-000000000000 $token"
printf '{"ServerURL":"registry.example.com","Username":"u","Secret":"%s"}' "$token" | "$split_images_dir/bin/docker-credential-sdtest" store
kept_nothing() {
  ! grep -rq "$token" "$split_images_dir" --exclude docker-credential-sdtest &&
    jq -e '. == {credHelpers: {"registry.example.com": "sdtest"}}' "$split_images_dir/docker/config.json" >/dev/null
}
expect "the helper keeps no token, and the docker config names only the helper" kept_nothing
refuses_unknown() { ! "$split_images_dir/bin/docker-credential-sdtest" version </dev/null; }
expect "the helper refuses what it doesn't know" refuses_unknown

# each cloud's cleanup, with stubs that record the calls: aks deletes the AcrPull assignment before the registry, through the run's guard
calls=$scratch/calls
deleted() { echo "deleted $*" >>"$calls"; [[ ${FAKE_DELETE_FAIL:-} != "$1" ]]; }
split_images_dir=""
aks_case() {
  : >"$calls"
  split_images_acr_id=/subscriptions/s/resourceGroups/setdrift-e2e-testing-rg/providers/Microsoft.ContainerRegistry/registries/sde2e$run
  split_images_assignment=$split_images_acr_id/providers/Microsoft.Authorization/roleAssignments/a1
  split_images_ar_repo="" split_images_ecr_repo=""
  split_images_cleanup >/dev/null 2>&1
}
aks_case
expect "aks: the assignment goes first, then the registry" \
  test "$(cat "$calls")" = "deleted role-assignment $split_images_assignment"$'\n'"deleted resource $split_images_acr_id"
aks_fails() { ! FAKE_DELETE_FAIL=$1 aks_case; }
expect "aks: a failed delete of the registry fails the cleanup" aks_fails resource
expect "aks: a failed delete of the assignment fails the cleanup" aks_fails role-assignment
# ecr: a repository that's already gone counts as gone, one that can't be deleted fails the cleanup
mkdir -p "$scratch/bin"
cat >"$scratch/bin/aws" <<'SH'
#!/usr/bin/env bash
echo "aws $*" >>"$FAKE_CALLS"
case $FAKE_ECR in
  ok) echo '{}' ;;
  gone) echo 'An error occurred (RepositoryNotFoundException) when calling the DeleteRepository operation: no repo' >&2; exit 254 ;;
  *) echo 'An error occurred (AccessDeniedException) when calling the DeleteRepository operation' >&2; exit 254 ;;
esac
SH
cat >"$scratch/bin/gcloud" <<'SH'
#!/usr/bin/env bash
echo "gcloud $*" >>"$FAKE_CALLS"
[[ $FAKE_AR == ok ]] || { echo 'ERROR: (gcloud.artifacts.repositories.delete) PERMISSION_DENIED: denied' >&2; exit 1; }
SH
chmod +x "$scratch/bin/aws" "$scratch/bin/gcloud"
ecr_case() {
  : >"$calls"
  split_images_acr_id="" split_images_ar_repo="" split_images_ecr_repo=setdrift-e2e-split-$run
  PATH=$scratch/bin:$PATH FAKE_CALLS=$calls FAKE_ECR=$1 E2E_CLI_DEADLINE=5 E2E_RETRY_FIRST_PAUSE=0 split_images_cleanup >/dev/null 2>&1
}
ecr_both() { ecr_case ok && [ "$(grep -c 'ecr delete-repository' "$calls")" = 2 ]; }
expect "eks: both repositories deleted" ecr_both
expect "eks: repositories already gone are gone" ecr_case gone
not() { ! "$@"; }
expect "eks: a repository that can't be deleted fails the cleanup" not ecr_case denied
ar_case() {
  : >"$calls"
  split_images_acr_id="" split_images_ecr_repo="" split_images_ar_repo=setdrift-e2e-split-$run project=acme-e2e zone=us-central1-a
  PATH=$scratch/bin:$PATH FAKE_CALLS=$calls FAKE_AR=$1 E2E_CLI_DEADLINE=5 E2E_RETRY_FIRST_PAUSE=0 split_images_cleanup >/dev/null 2>&1
}
ar_named() { ar_case ok && grep -q "artifacts repositories delete setdrift-e2e-split-$run --project acme-e2e --location us-central1 " "$calls"; }
expect "gke: the repository deleted, in the zone's region" ar_named
expect "gke: a repository that can't be deleted fails the cleanup" not ar_case denied
split_images_acr_id="" split_images_assignment="" split_images_ar_repo="" split_images_ecr_repo=""
expect "a run that made no registry cleans up nothing and passes" split_images_cleanup

# the real path: build this checkout's images, push them to a registry on this machine and pull each back by the digest the push gave
if docker info >/dev/null 2>&1; then
  reg=setdrift-split-images-test-$$
  docker run -d --rm --name "$reg" -p 127.0.0.1::5000 mirror.gcr.io/library/registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373 >/dev/null
  port=$(docker port "$reg" 5000/tcp | head -1 | sed 's/.*://')
  split_images_dir=$scratch/push
  split_images_host=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
  mkdir -p "$split_images_dir/docker"
  echo '{}' >"$split_images_dir/docker/config.json"
  expect "this checkout's agent and gatekeeper build" split_images_build
  expect "both push, and the registry's digests are kept" split_images_send "localhost:$port/setdrift-e2e-split-$run"
  pulled() {
    local ref
    for ref in "$split_agent" "$split_gatekeeper"; do
      [[ $ref =~ ^localhost:$port/setdrift-e2e-split-$run/(agent|gatekeeper)@sha256:[0-9a-f]{64}$ ]] || return 1
      docker rmi "$ref" >/dev/null 2>&1 || true
      docker pull -q --platform "linux/$split_images_arch" "$ref" >/dev/null || return 1
    done
  }
  expect "each image pulls back by its digest" pulled
  # the chart's roles-now Job runs sync-roles, which an agent older than the chart doesn't have
  # read from the image's binary, not run, since the image may be for another architecture than this machine's
  syncer() {
    local c ok=1
    c=$(docker create --platform "linux/$split_images_arch" "$split_agent") || return 1
    docker cp "$c:/usr/bin/setdrift-agent" "$scratch/setdrift-agent" >/dev/null && grep -aq 'setdrift-agent sync-roles' "$scratch/setdrift-agent" && ok=0
    docker rm "$c" >/dev/null
    return "$ok"
  }
  expect "the agent pushed has the role syncer the chart runs" syncer
  docker rmi "$split_agent" "$split_gatekeeper" >/dev/null 2>&1 || true
else
  say "FAILED: docker isn't running, the build and push cases need it"
  fails=$((fails + 1))
fi

if ((fails)); then say "$fails failed"; exit 1; fi
say "all passed"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
