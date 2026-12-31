#!/usr/bin/env bash
# runs the whole ground-truth suite with no cloud, so a harness bug shows up for free before a real run bills for it
# each cloud's fixture is a one-node kind cluster, and az, aws, gcloud, dig and curl are fake/cloud.py, which answers from what the run applied there,
# fake/cloud.py controller writes the address each load balancer would get, so every step runs for real against kind,
# the apply, the probes, the export, translate, the target apply, the judge, the record, the namespace deletes, the sweep, the guard and the findings check
# a fake run's facts are shapes for the harness to read, never evidence, so its passes and fails say the harness ran, not that a rule holds
#
#   fake.sh [run.sh arguments]
#
# it never calls a cloud, run.sh refuses GT_FAKE=1 unless each of those CLIs on PATH is the fake and each kubeconfig is a local cluster
# GT_FAKE_HOME keeps the run folder, the locks and the kubeconfigs there, otherwise a temporary folder it removes
# GT_FAKE_KEEP=1 leaves the kind clusters up for the next fake run, which uses them again, otherwise they are deleted when it ends
# KIND_NODE_IMAGE sets their node image, kindest/node:v1.37.0 by default, GT_FAKE_AGENT_IMAGE the local image of the stand-in agent, alpine:3.22 by default
#
# the values fake/cloud.py plants are made here for each run, 12 random characters or more each, which it checks, and never put in env or an argument:
# fake/cloud.py reads them on stdin, and run.sh hands all but FAKE_SEEN to its redactor on descriptor 3, GT_KNOWN_FD, as the values the run planted,
# so FAKE_SEEN is hidden only by what the redactor learns from a rule
# it passes when every check of the capture passes and run.sh failed on nothing but the cases' verdicts, which on a fake run are shapes, not evidence
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=../e2e-lib.sh
source "$here/../e2e-lib.sh"
# every kubectl call gets a deadline, the fake cloud CLIs answer at once, and run.sh binds its own
e2e_bound_clis 600
for t in kind kubectl docker python3 jq; do type -P "$t" >/dev/null || { say "fake.sh needs $t"; exit 1; }; done

home=${GT_FAKE_HOME:-}
made_home=0
if [[ -z $home ]]; then home=$(mktemp -d "${TMPDIR:-/tmp}/gt-fake.XXXXXX"); made_home=1; fi
mkdir -p "$home"
image=${KIND_NODE_IMAGE:-kindest/node:v1.37.0}
agent_image=${GT_FAKE_AGENT_IMAGE:-alpine:3.22}
ctl=""

cleanup() {
  local rc=$? c
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  [[ -z $ctl ]] || kill "$ctl" 2>/dev/null || true
  if [[ ${GT_FAKE_KEEP:-} != 1 ]]; then
    for c in aws azure gcp; do kind delete cluster --name "sd-gt-fake-$c" >/dev/null 2>&1 || say "couldnt delete kind cluster sd-gt-fake-$c"; done
  fi
  ((made_home == 0)) || rm -rf "$home"
  exit "$rc"
}
e2e_traps cleanup

# each cloud's stand-in, made once, its kubeconfig named as the real fixture's context is, which the Azure guard checks
# the ones still to make take their slots at the first create, one each, so the run never holds one while it waits for another
up=$(kind get clusters 2>/dev/null || true)
missing=0
for c in aws azure gcp; do grep -qx "sd-gt-fake-$c" <<<"$up" || missing=$((missing + 1)); done
for c in aws azure gcp; do
  name=sd-gt-fake-$c kc=$home/kube-$c
  if ! grep -qx "$name" <<<"$up"; then
    E2E_KIND_RUN_SLOTS=$missing e2e_kind_create --name "$name" --image "$image" --wait 120s >&2
    # the later ones use the slots the first took
    missing=0
  fi
  kind get kubeconfig --name "$name" >"$kc"
  [[ $c != azure ]] || kubectl --kubeconfig "$kc" config rename-context "kind-$name" "${FIXTURE_AZURE_CLUSTER:-setdrift-fixture}" >/dev/null
  # the agent's image, which the planted Pod runs too on every cluster, goes in by ctr, since kind load fails on a multi-platform image whose other
  # platforms docker didnt pull
  docker save "$agent_image" | docker exec -i "$name-control-plane" ctr --namespace=k8s.io images import --digests --snapshotter=overlayfs - >/dev/null
  kubectl --kubeconfig "$kc" apply -f "$here/fake/$c.yaml" >/dev/null
done

# fake_rand takes a count and a set of characters and prints that many of them at random, tr stopped by a closed pipe once head has them
fake_rand() { LC_ALL=C tr -dc "$2" </dev/urandom | head -c "$1" || true; }
FAKE_SECRET=sd-fake-s3cr3t-$(fake_rand 12 'A-Za-z0-9')
FAKE_PLAIN=$(fake_rand 16 'a-z')
FAKE_SPLIT=$(fake_rand 16 'A-Za-z0-9')
FAKE_SEEN=$(fake_rand 16 'a-z0-9')
for v in "$FAKE_SECRET" "$FAKE_PLAIN" "$FAKE_SPLIT" "$FAKE_SEEN"; do
  ((${#v} >= 12)) || { say "FAILED: a planted value is under 12 characters, so a capture could hold it as an ordinary word"; exit 1; }
done
[[ $(printf '%s\n' "${FAKE_SECRET#sd-fake-s3cr3t-}" "$FAKE_PLAIN" "$FAKE_SPLIT" "$FAKE_SEEN" | sort -u | wc -l | tr -d ' ') == 4 ]] ||
  { say "FAILED: two planted values are the same"; exit 1; }
# fake_values prints the planted values as JSON, for fake/cloud.py's stdin, by printf, a builtin, so no value is ever in a process's arguments,
# letters, digits and dashes only, so none needs escaping
fake_values() {
  printf '{"secret": "%s", "plain": "%s", "split": "%s", "seen": "%s"}\n' "$FAKE_SECRET" "$FAKE_PLAIN" "$FAKE_SPLIT" "$FAKE_SEEN"
}
# fake_known prints the values the run hands its redactor, one a line in base64, all but FAKE_SEEN
fake_known() {
  local v
  for v in "$FAKE_SECRET" "$FAKE_PLAIN" "$FAKE_SPLIT"; do printf %s "$v" | base64 | tr -d '\n'; echo; done
}

export GT_FAKE=1 GT_FAKE_LOG=$home/fake-calls.log XDG_CACHE_HOME=$home/cache
export GT_KUBECONFIG_AWS_FIXTURE=$home/kube-aws GT_KUBECONFIG_AZURE_FIXTURE=$home/kube-azure GT_KUBECONFIG_GCP_FIXTURE=$home/kube-gcp
export GT_FAKE_PLANT_IMAGE=$agent_image
export FIXTURE_AWS_PROFILE=fake FIXTURE_GCP_PROJECT=fake-project SETDRIFT_TOKEN=fake SETDRIFT_API=https://findings.fake.invalid
export PATH=$here/fake/bin:$PATH
python3 -I "$here/fake/cloud.py" controller 2>>"$home/fake-controller.log" < <(fake_values) &
ctl=$!
say "fake run, its clusters sd-gt-fake-aws, -azure and -gcp, its folder $home"
rc=0
set +e
GT_KNOWN_FD=3 "$here/run.sh" "$@" 3< <(fake_known) 2>&1 | tee "$home/run.log"
rc=${PIPESTATUS[0]}
set -e
say "run.sh exited $rc, the fake's calls are in $GT_FAKE_LOG, $(grep -c ' UNHANDLED ' "$GT_FAKE_LOG" 2>/dev/null || true) of them unhandled"
# a fake run's cases fail, their verdicts are shapes, so run.sh's 1 is a pass when the report was its only failure
if ((rc == 1)) && grep -q '^gt: a case failed' "$home/run.log" && ! grep -qE 'FAILED:|WARNING: a lane failed|WARNING: the capture' "$home/run.log"; then
  say "ok: run.sh failed only on the cases' verdicts, which a fake run doesnt judge"
  rc=0
fi

# the checks of the capture, a fake run always has failed cases, so each is captured: every field of manifest.json is there,
# the planted objects were captured, no raw read is left, and the secrets fake/cloud.py planted in every namespace of the run in every shape,
# see planted_objects, are nowhere in the run folder or run.sh's output, byte for byte, in base64 once or twice, hex or URL-encoded, nor a half
# of a split one, nor a PEM
bad=0
# fake_forms takes a value and prints each form fake.sh looks for, one a line: as is, which is URL-encoded too, being letters, digits and dashes,
# base64 once and twice, and hex, each value given to a tool on stdin, never as an argument
fake_forms() {
  printf '%s\n' "$1"
  printf %s "$1" | base64 | tr -d '\n'
  echo
  printf %s "$1" | base64 | tr -d '\n' | base64 | tr -d '\n'
  echo
  printf %s "$1" | od -An -tx1 | tr -d ' \n'
  echo
}
# fake_patterns prints every pattern the search looks for, one a line, read by grep -f from a pipe: a PEM, every form of each value,
# and the halves the log splits a value into
fake_patterns() {
  local v
  echo 'BEGIN PRIVATE KEY'
  for v in "$FAKE_SECRET" "$FAKE_PLAIN" "$FAKE_SPLIT" "$FAKE_SEEN"; do fake_forms "$v"; done
  printf '%s\n' "${FAKE_SPLIT:0:8}" "${FAKE_SPLIT:8}" "${FAKE_PLAIN:0:8}" "${FAKE_PLAIN:8}"
}
for run in "$XDG_CACHE_HOME"/setdrift-e2e/groundtruth-*; do
  [[ -d $run ]] || continue
  m=$run/capture/manifest.json
  if [[ ! -f $m ]]; then
    say "FAILED: the run left no capture, $m isnt there"
    bad=1
    continue
  fi
  missing=$(jq -r --argjson want "$(sed -n "s/^gt_cap_fields='\(.*\)'$/\1/p" "$here/lib/capture.sh")" '$want - (.fields | keys) | .[]' "$m") || missing="manifest.json doesnt parse"
  [[ -z $missing ]] || { say "FAILED: manifest.json lacks the fields $(tr '\n' ' ' <<<"$missing")"; bad=1; }
  [[ $(jq '[.items[] | select(.field == "namespaces" and .status == "ok")] | length' "$m") -gt 0 ]] || { say "FAILED: no namespace of a failed case was captured"; bad=1; }
  # the planted objects must have been read, or the check below proves nothing: the Pod's log and describe, and the ConfigMap
  [[ -n $(find "$run/capture" -path '*/logs/shop-planted.shop.log' -print -quit) ]] || { say "FAILED: no capture holds the planted Pod's log"; bad=1; }
  grep -rqlF --include=describe.txt 'shop-planted' "$run/capture" || { say "FAILED: no describe of a capture holds the planted objects"; bad=1; }
  grep -rqlF --include=objects.json '"shop-planted"' "$run/capture" || { say "FAILED: no capture holds the planted ConfigMap"; bad=1; }
  raws=$(find "$run" \( -name '*.raw' -o -name capture-raw -o -name '.redact-*' \) -print 2>&1) || raws="find failed: $raws"
  [[ -z $raws ]] || { say "FAILED: raw reads are left in $(tr '\n' ' ' <<<"$raws")"; bad=1; }
  # grep says 0 when it found one, 1 when it found none, and anything else is an error, which never counts as clean
  grc=0
  leaks=$(grep -rlF -f <(fake_patterns) "$run" "$home/run.log" 2>&1) || grc=$?
  case $grc in
    0)
      # what the capture or run.sh wrote is the harness's leak, any other file of the run folder is setdrift's own output, its export and
      # translations, which setdrift's redaction must hide, see #548
      own=$(grep -E "^$run/capture/|^$home/run.log$" <<<"$leaks" || true)
      cli=$(grep -vE "^$run/capture/|^$home/run.log$" <<<"$leaks" || true)
      [[ -z $own ]] || say "FAILED: a planted secret is in $(wc -l <<<"$own" | tr -d ' ') files the capture wrote: $(tr '\n' ' ' <<<"$own")"
      [[ -z $cli ]] || say "FAILED: a planted secret is in $(wc -l <<<"$cli" | tr -d ' ') files of setdrift's own output, its export and translations, which its redaction must hide: $(head -5 <<<"$cli" | tr '\n' ' ')"
      bad=1
      ;;
    1) ;;
    *) say "FAILED: the search for the planted secrets failed, exit $grc: $leaks"; bad=1 ;;
  esac
  ((bad)) || say "ok: the capture of $(basename "$run") has every field, and the planted secrets are in none of its files"
done
((bad == 0)) || rc=1
e2e_done=1
exit "$rc"

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
