#!/usr/bin/env bash
# holds what every e2e script shares, sourced by aks.sh, gke.sh, populate.sh, cloud-run.sh, cluster.sh, restore.sh and preflight.sh
# it retries a call only on the transient errors of its class and fails at once on anything else, like quota, policy, stockout or auth
# it gates a fresh cluster before any load, keeps one folder per run, dumps diagnostics when a phase fails and tears down in order
# every global it sets starts with e2e_, and its locals never take a name a script uses, like name, context, nodes, started or config
# a local named like a global of the caller hides it from every function the caller passes in, which is how phase once broke aks.sh
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
#
# a script sets e2e_ctx to its kubeconfig context and e2e_keep to its folder (e2e_keep_dir makes one) before the gates and diagnostics

# say takes a message and prints it to stderr with the UTC time, unless the script already has its own
declare -F say >/dev/null || say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }

# the AWS CLI retries throttling and 5xx itself in adaptive mode, so aws calls need no retry of ours except our own long polls
export AWS_RETRY_MODE=${AWS_RETRY_MODE:-adaptive} AWS_MAX_ATTEMPTS=${AWS_MAX_ATTEMPTS:-10}

# the versions of what populate.sh installs, downloaded and checked by e2e_fetch_inputs before any cluster bills
e2e_argocd_version=v3.6.1
e2e_flux_version=v2.10.0
e2e_eso_chart_version=2.15.0
# the image of the DNS probe Pod, from registry.k8s.io, which every cloud reaches and which rate limits anonymous pulls far less than public.ecr.aws
e2e_probe_image=registry.k8s.io/e2e-test-images/busybox:1.36.1-1
e2e_inputs=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/inputs
e2e_lib_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# the values every test install of charts/setdrift-agent adds, each SetDrift container's request equal to its limit
# shellcheck disable=SC2034 # read by split.sh, split-steps.sh and agent.sh
e2e_capped_values=$e2e_lib_dir/capped-values.yaml

# the errors no retry can fix, checked before any class, so a run fails at once with the full error instead of waiting out its deadline
e2e_fatal='QuotaExceeded|exceeds? (the )?quota|quota exceeded|RequestDisallowedByPolicy|disallowed by policy|ZONE_RESOURCE_POOL_EXHAUSTED|SkuNotAvailable|AllocationFailed|OverconstrainedAllocationRequest|AuthorizationFailed|InvalidAuthenticationToken|ExpiredToken|InvalidClientTokenId|AccessDenied|PERMISSION_DENIED|AADSTS|refresh token has expired|You must be logged in|Please run .az login|admission webhook .* denied the request'

# the transient errors of each class, a call is retried only when its error matches its class
e2e_transient_kube='TLS handshake timeout|connection refused|i/o timeout|no such host|connection reset|unexpected EOF|http2: client connection lost|server is currently unable to handle the request|etcdserver: (request timed out|leader changed)|Too Many Requests|TooManyRequests|failed calling webhook|no endpoints available for service|context deadline exceeded|Client\.Timeout exceeded|request canceled|the object has been modified|Internal error occurred|ServiceUnavailable|net/http: timeout|connection timed out|the server was unable to return a response|ensure CRDs are installed first|no matches for kind|the server could not find the requested resource|unable to recognize|error looking up service account [^ ]+: serviceaccount "default" not found'
e2e_transient_helm="$e2e_transient_kube|failed to fetch|failed to download|could not download|another operation \(install/upgrade/rollback\) is in progress"
e2e_transient_az='\(429\)|TooManyRequests|Too Many Requests|InternalServerError|ServiceUnavailable|GatewayTimeout|BadGateway|AnotherOperationInProgress|OperationNotAllowed.*in progress|PrincipalNotFound|does not exist in the directory|No subscriptions found|RetryableError|Connection aborted|Connection reset|timed out|Max retries exceeded|RemoteDisconnected'
e2e_transient_gcloud='concurrent policy changes|operation .* (is )?(currently|already) (running|in progress)|already an operation|FAILED_PRECONDITION|code=429|\[429\]|Error 429|code=503|\[503\]|Error 503|UNAVAILABLE|Internal error|try again|Connection reset|timed out'
e2e_transient_aws='Throttling|RequestLimitExceeded|TooManyRequests|ServiceUnavailable|InternalError|InternalFailure|Could not connect to the endpoint|Read timeout|Connection was closed'
# a setdrift call that talks to a cluster, retried only when the cluster's API server didnt answer, setdrift's own can't reach line,
# cmd/setdrift/kubeconfig.go, or client-go's network and timeout errors, never an error of the call itself
e2e_transient_reach="can't reach the API server|TLS handshake timeout|connection refused|i/o timeout|connection reset|unexpected EOF|http2: client connection lost|server is currently unable to handle the request|etcdserver: request timed out|Too Many Requests|context deadline exceeded|Client\\.Timeout exceeded|net/http: timeout|connection timed out|the server was unable to return a response"
# e2e_cut is what e2e_timed says when its limit cut a call, in any class a cut is retried once with a fresh deadline, never more, see retry
e2e_cut='took over [0-9]+s and was stopped'
# a download of a pinned input, curl's 5xx, 429 and 408 answers and its network errors by exit code, and helm pull's, never a 404 or a bad digest
e2e_transient_fetch='returned error: (5[0-9][0-9]|429|408)|curl: \((5|6|7|16|18|28|35|52|55|56|92)\)|failed to fetch|failed to download|could not download|5[0-9][0-9] [A-Z][a-z]+|TLS handshake timeout|connection reset|connection refused|i/o timeout|no such host|unexpected EOF|Client\.Timeout exceeded'

# the errors that say a thing doesnt exist, each cloud's own code, never a bare "not found",
# which a missing command, profile or subscription says too
# read by the scripts that source this file
# shellcheck disable=SC2034
e2e_cfn_gone='Stack with id [^ ]+ does not exist'
# shellcheck disable=SC2034
e2e_az_gone='\((ResourceNotFound|ResourceGroupNotFound|ParentResourceNotFound|NotFound)\)|"code": ?"(ResourceNotFound|NotFound)"|Code: (ResourceNotFound|ResourceGroupNotFound|ParentResourceNotFound)'

# e2e_gcp_gone_of takes a project, a zone or region and the rest of a resource's path, like clusters/shop, and prints the pattern of the error
# that says that resource doesnt exist, GKE's "Not found: projects/..." or Compute's "The resource 'projects/...' was not found"
# it names the resource's own project, location and name, so a not found of another zone, region or project, or any other error, is a failed read
e2e_gcp_gone_of() {
  local path
  path=$(printf 'projects/%s/(zones|regions|locations)/%s/%s' "$1" "$2" "$3" | sed 's/\./\\./g')
  printf "(Not found: |The resource ')%s([.' ]|\$)" "$path"
}

# the namespaces the fixtures make, which a fixture run renames sd-e2e-<run>-<name> so they are its own and easy to tell apart
e2e_fixture_namespaces="sd-apps sd-ssa sd-imperative sd-flux sd-argo sd-helm sd-identity"

# e2e_ns takes a namespace of the fixtures and prints the name it has in this run
# on a fixture run, when E2E_FIXTURE_RUN holds the run's id, sd-apps is sd-e2e-<run>-apps, on any other run its sd-apps
e2e_ns() {
  local n
  if [[ -n ${E2E_FIXTURE_RUN:-} ]]; then
    for n in $e2e_fixture_namespaces; do
      [[ $1 == "$n" ]] && { echo "sd-e2e-$E2E_FIXTURE_RUN-${1#sd-}"; return 0; }
    done
  fi
  echo "$1"
}

# e2e_reads_stdin takes a command and succeeds when it reads its input from stdin, like kubectl apply -f -
e2e_reads_stdin() {
  local prev=""
  local arg
  for arg in "$@"; do
    # checking if the argument names stdin as a file, if so the command reads stdin
    [[ $arg == --filename=- || $arg == -f- ]] && return 0
    [[ $arg == - && ($prev == -f || $prev == --filename) ]] && return 0
    prev=$arg
  done
  return 1
}

# retry takes a class (kube, reach, helm, az, gcloud, aws, fetch or none), a deadline in seconds, -- and a command
# it runs the command and, while its error matches the transient errors of the class, waits 5, 10, 20 then 30 seconds and runs it again
# E2E_RETRY_FIRST_PAUSE sets the first wait, the tests set it to 0
# an error that matches e2e_fatal or no transient error fails at once, and the error is printed in full either way
# stdin is kept in a file first, so a retried kubectl apply -f - gets its input again
# only short calls go through it, never an outer wait like helm --wait or kubectl wait, which would retry for their whole timeout
retry() {
  local cls=$1 limit=$2 pattern end attempt=0 pause=${E2E_RETRY_FIRST_PAUSE:-5} rc err input="" cuts=0
  shift 2
  [[ ${1:-} == -- ]] && shift
  case $cls in
    kube) pattern=$e2e_transient_kube ;;
    reach) pattern=$e2e_transient_reach ;;
    helm) pattern=$e2e_transient_helm ;;
    az) pattern=$e2e_transient_az ;;
    gcloud) pattern=$e2e_transient_gcloud ;;
    aws) pattern=$e2e_transient_aws ;;
    fetch) pattern=$e2e_transient_fetch ;;
    none) pattern='^$' ;;
    *) say "retry: unknown class $cls"; return 2 ;;
  esac
  end=$(( $(date +%s) + limit ))
  # checking if the command reads stdin, if so its kept in a file for every attempt
  if e2e_reads_stdin "$@"; then
    input=$(mktemp)
    cat >"$input"
  fi
  err=$(mktemp)
  while :; do
    attempt=$((attempt + 1))
    rc=0
    if [[ -n $input ]]; then
      "$@" <"$input" 2>"$err" || rc=$?
    else
      "$@" 2>"$err" || rc=$?
    fi
    # checking if the command worked, if so its warnings still show and retry is done
    if ((rc == 0)); then
      cat "$err" >&2
      rm -f "$err" ${input:+"$input"}
      return 0
    fi
    # checking if a ctrl-c stopped it, if so it is never tried again, the run is going to its cleanup
    if ((rc == 130 || rc == 131)); then
      cat "$err" >&2
      rm -f "$err" ${input:+"$input"}
      return "$rc"
    fi
    # checking if the deadline cut it, if so it gets one more try whatever the class and the time left, and a second cut fails
    if grep -qE "$e2e_cut" "$err"; then
      cuts=$((cuts + 1))
      cat "$err" >&2
      if ((cuts > 1)); then
        say "cut by its deadline again, not retried: $(printf '%s ' "$@" | cut -c1-80)"
        rm -f "$err" ${input:+"$input"}
        return "$rc"
      fi
      say "cut by its deadline, trying once more: $(printf '%s ' "$@" | cut -c1-80)"
      continue
    fi
    # checking if the error is one no retry fixes, or isnt transient for the class, or the deadline would pass, if so it fails now
    if grep -qiE "$e2e_fatal" "$err" || ! grep -qE "$pattern" "$err" || (( $(date +%s) + pause > end )); then
      cat "$err" >&2
      if grep -qiE "$e2e_fatal" "$err"; then say "not retried, the error is one a retry cant fix: $(printf '%s ' "$@" | cut -c1-80)"; fi
      rm -f "$err" ${input:+"$input"}
      return "$rc"
    fi
    say "transient error (try $attempt), again in ${pause}s, from $(printf '%s ' "$@" | sed 's/--context [^ ]* //; s/--request-timeout=[^ ]* //' | cut -c1-80): $(grep -E "$pattern" "$err" | head -1 | cut -c1-120)"
    sleep "$pause"
    pause=$((pause * 2 > 30 ? 30 : pause * 2))
  done
}

# e2e_sd takes a setdrift command that reads or checks a cluster, export, verify or a diff with context:, and runs it, again only while
# the cluster's API server didnt answer, see e2e_transient_reach, for up to E2E_SD_RETRY_SECONDS, 15 minutes by default, any other error fails at once
e2e_sd() { retry reach "${E2E_SD_RETRY_SECONDS:-900}" -- "$@"; }

# e2e_fresh takes a folder and a command, deletes the folder and runs the command, so a retried export writes into an empty folder as its first try did
e2e_fresh() {
  local dir=$1
  shift
  rm -rf "$dir"
  "$@"
}

# kc takes kubectl arguments and runs them against e2e_ctx, with a 60 second request timeout, retried on the kube class for up to 5 minutes
# it is for repeatable verbs only, get, apply, patch, label and annotate with --overwrite, delete with --ignore-not-found, never wait, exec or logs
kc() { retry kube "${E2E_RETRY_SECONDS:-300}" -- kubectl --context "${e2e_ctx:?e2e_ctx is not set}" --request-timeout=60s "$@"; }

# e2e_wait_until takes a deadline in seconds, a description and a command, and runs the command every 10 seconds until it succeeds
# a failed try, like an API blip, only means another try, so it replaces kubectl wait, which drops its watch on a slow API
e2e_wait_until() {
  local limit=$1 what=$2 end
  shift 2
  end=$(( $(date +%s) + limit ))
  until "$@" 2>/dev/null; do
    # checking if the deadline passed, if so the wait fails with what it waited for
    if (( $(date +%s) >= end )); then
      say "FAILED: $what, not within ${limit}s"
      return 1
    fi
    sleep 10
  done
}

# e2e_agent_log takes kubectl's arguments that name the cluster, like --context shop, and prints the log of the fixture's agent
# it prints each container's log before its last restart, then its log now, all of it, not since a time, so a restart during the cleanup keeps the lines
# the findings check pairs by snapshot id, the agent is in FIXTURE_AGENT_NAMESPACE, setdrift by default, found by the label of the agent's chart
e2e_agent_log() {
  local logs
  logs=(-n "${FIXTURE_AGENT_NAMESPACE:-setdrift}" logs -l app.kubernetes.io/name=setdrift-agent --all-containers --tail=-1)
  # a container that never restarted has no log before, so that read failing is expected
  kubectl "$@" --request-timeout=60s "${logs[@]}" --previous 2>/dev/null || true
  kubectl "$@" --request-timeout=60s "${logs[@]}"
}

# e2e_agent_sent takes the times the cleanup began and the run's objects were gone from the cluster, as epoch seconds, reads the agent's log on stdin,
# and judges the agent's newest snapshot taken since the cleanup began, pairing its snapshot line and its sent line by the snapshot's id, printing one line that says why
# it exits 0 when that snapshot was sent with no note, 2 when it was sent with a note, like quarantined for review, or dropped, so its findings wont close,
# 3 while one can still come: before E2E_AGENT_QUIET seconds after the objects were gone, 360 by default, with no snapshot since the cleanup began,
# with the newest not sent yet, or with a capture that failed after it, and anything else, like python failing, fails the check
# a snapshot from before the cleanup shows the run's objects, so it never counts, however it was sent
# the agent takes a snapshot at most 5 settle times, 5 minutes with the chart's 60s, after a change, and a minute covers its capture,
# so once that has passed the newest snapshot was taken after the run's last object went, whichever trigger took it
# a capture still going past that leaves a newest snapshot that may show the run's objects, so the findings poll fails red, never green
e2e_agent_sent() {
  local py
  # the script is an argument, so the log is what python reads on stdin
  py=$(cat <<'PY'
import datetime, json, re, sys
begun, gone, quiet, now = (int(a) for a in sys.argv[1:5])
# the steps of a capture that log an error and leave no snapshot, internal/agent/agent.go fail
broke = {"capture", "seal", "compress", "save state", "buffer", "self-check", "prepare"}
def epoch(s):
    m = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)", s if isinstance(s, str) else "")
    if not m:
        return None
    t = (datetime.datetime.strptime(m[1], "%Y-%m-%dT%H:%M:%S") - datetime.datetime(1970, 1, 1)).total_seconds()
    t += float("0." + (m[2] or "0"))
    if m[3] != "Z":
        t -= (1 if m[3][0] == "+" else -1) * (int(m[3][1:3]) * 3600 + int(m[3][4:6]) * 60)
    return t
taken, noted, dropped, failed = {}, {}, set(), []
for line in sys.stdin:
    try:
        r = json.loads(line)
    except ValueError:
        continue
    if not isinstance(r, dict):
        continue
    t, m, i = epoch(r.get("time")), r.get("msg"), r.get("id")
    if r.get("level") == "ERROR" and m in broke and t is not None:
        failed.append((t, m))
    if not isinstance(i, str) or not i:
        continue
    if m == "snapshot" and t is not None:
        taken[i] = t
    elif m == "sent":
        noted[i] = "note" in r or r.get("level") != "INFO"
    elif m == "dropped":
        dropped.add(i)
if now < gone + quiet:
    print("waiting %ds more, the agent may still take a snapshot after the run's objects went" % (gone + quiet - now))
    sys.exit(3)
since = {i: t for i, t in taken.items() if t >= begun}
if not since:
    print("the agent took no snapshot since the cleanup began, %d snapshot lines are older" % len(taken))
    sys.exit(3)
i = max(since, key=since.get)
age = "taken %ds %s the run's objects were gone" % (abs(since[i] - gone), "after" if since[i] >= gone else "before")
later = [m for t, m in failed if t > since[i]]
if later:
    print("the agent's capture failed at %s after its newest snapshot %s, %s, see the agent's log" % (later[-1], i, age))
    sys.exit(3)
if i in dropped:
    print("the agent's newest snapshot %s, %s, was dropped, the destination refused it for good" % (i, age))
    sys.exit(2)
if i not in noted:
    print("the agent's newest snapshot %s, %s, isn't sent yet" % (i, age))
    sys.exit(3)
if noted[i]:
    print("the agent's newest snapshot %s, %s, was sent with a note, like quarantined for review, so it closes no finding, the note is in the agent's log" % (i, age))
    sys.exit(2)
print("the agent sent its newest snapshot %s, %s" % (i, age))
PY
  )
  python3 -I -c "$py" "$1" "$2" "${E2E_AGENT_QUIET:-360}" "$(date +%s)"
}

# e2e_agent_wait takes a deadline as epoch seconds, the times the cleanup began and the run's objects were gone, and kubectl's arguments that name the cluster,
# and waits until the agent has sent its newest snapshot with no note, see e2e_agent_sent, polling every E2E_AGENT_POLL seconds, 10 by default
# a snapshot sent with a note or dropped fails at once, as no later one comes while nothing changes, and the deadline fails it with the last reason
e2e_agent_wait() {
  local end=$1 begun=$2 gone=$3 logs why rc
  shift 3
  while :; do
    if logs=$(e2e_agent_log "$@" 2>/dev/null); then
      rc=0
      why=$(e2e_agent_sent "$begun" "$gone" <<<"$logs") || rc=$?
    else
      rc=3 why="couldn't read the agent's log"
    fi
    case $rc in
      0) say "ok: $why"; return 0 ;;
      3) ;;
      *) say "FAILED: ${why:-the log of the agent could not be judged}"; return 1 ;;
    esac
    if (( $(date +%s) >= end )); then
      say "FAILED: the agent sent no snapshot of the cleaned cluster by the findings check's deadline, $why"
      return 1
    fi
    sleep "${E2E_AGENT_POLL:-10}"
  done
}

# e2e_keep_dir takes a name like aks and makes the folder the run keeps its snapshots, diagnostics and teardown snapshot in, at the start of the run
# it holds no secret values, but it names the cloud account, so it never goes into Git
e2e_keep_dir() {
  e2e_keep=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}/$1-$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$e2e_keep"
}

# e2e_studio_only takes what is starting and succeeds on the Studio, where fixture runs start, and stops it on any other host
# a run's lock and a test cluster's .up stamp are files on the host it runs on, so the Studio's backstop sees only the Studio's own
# and would down a cluster a run from another host is using, E2E_NOT_STUDIO=1 starts one elsewhere anyway, with a warning
e2e_studio_only() {
  local host
  host=$(hostname -s 2>/dev/null || hostname)
  [[ $host == studio ]] && return 0
  if [[ ${E2E_NOT_STUDIO:-} == 1 ]]; then
    say "WARNING: $1 on $host, not the Studio, the Studio's backstop can't see its lock and may down its cluster mid-run"
    return 0
  fi
  say "REFUSED: $1 starts only on the Studio, this is $host, set E2E_NOT_STUDIO=1 to start it here anyway"
  return 1
}

# e2e_mkdir_once takes a folder and makes it, failing when it is already there, the test and set every lock is built on
# it is perl's mkdir, the one mkdir(2) call, since the mkdir of uutils coreutils, which Ubuntu 26.04 ships, can let two racers both succeed
e2e_mkdir_once() { perl -e 'mkdir($ARGV[0]) or exit 1' "$1" 2>/dev/null; }

# e2e_lock takes a cloud and takes its lock, so two runs on one cloud never race, a lock whose run has ended is taken over
# taking it is one e2e_mkdir_once, and the pid goes in by a temporary file and a rename, so a reader never sees half a pid
# a takeover holds the lock's .takeover folder, renames the ended run's folder away and then makes a new one, so two takers never both win
e2e_lock() {
  local dir=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/locks/$1 holder stale
  mkdir -p "$(dirname "$dir")"
  if ! e2e_mkdir_once "$dir"; then
    holder=$(e2e_lock_holder "$dir")
    if e2e_lock_alive "$holder"; then
      say "another $1 run (pid ${holder/#starting/not yet written}) holds $dir, stopping before creating anything"
      return 1
    fi
    # only one taker at a time may take over, the folder is made by one e2e_mkdir_once and holds that takers pid
    if ! e2e_mkdir_once "$dir.takeover"; then
      say "another run is taking over the $1 lock at $dir, stopping before creating anything, remove $dir.takeover if no run is"
      return 1
    fi
    e2e_lock_pid "$dir.takeover"
    # reading the holder again under the takeover, since another taker may have finished one first
    holder=$(e2e_lock_holder "$dir")
    if e2e_lock_alive "$holder"; then
      rm -rf "$dir.takeover"
      say "another $1 run (pid ${holder/#starting/not yet written}) took the lock at $dir first, stopping before creating anything"
      return 1
    fi
    stale=$dir.stale.$$
    if mv "$dir" "$stale" 2>/dev/null; then rm -rf "$stale"; fi
    if ! e2e_mkdir_once "$dir"; then
      rm -rf "$dir.takeover"
      say "another $1 run took the lock at $dir first, stopping before creating anything"
      return 1
    fi
    # the pid goes in before the takeover folder goes, so no reader ever finds the new lock without either
    e2e_lock_pid "$dir"
    rm -rf "$dir.takeover"
    say "taking over the lock of an ended $1 run"
  else
    e2e_lock_pid "$dir"
  fi
  e2e_lock_dir=$dir
}

# e2e_lock_pid takes a lock folder and writes this run's pid in it, by a temporary file and a rename
e2e_lock_pid() {
  local tmp
  tmp=$(mktemp "$1/pid.XXXXXX")
  echo $$ >"$tmp"
  mv -f "$tmp" "$1/pid"
}

# e2e_lock_grace is how many seconds a lock folder, or its .takeover, with no pid yet counts as held,
# a run between its mkdir and its pid, read the same way by e2e_lock here and by lock_held in testclusters.sh
e2e_lock_grace=60

# e2e_lock_holder takes a lock folder and prints the pid that holds it, starting when it has no pid yet and is younger than e2e_lock_grace,
# or its age cant be read, and nothing when it has no pid and is older, or is gone
e2e_lock_holder() {
  local holder mt
  holder=$(cat "$1/pid" 2>/dev/null || true)
  [[ -n $holder ]] && { echo "$holder"; return 0; }
  [[ -d $1 ]] || return 0
  # GNU stat's -c %Y, then BSD stat's -f %m
  mt=$(stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || true)
  # the pid may have gone in meanwhile
  holder=$(cat "$1/pid" 2>/dev/null || true)
  [[ -n $holder ]] && { echo "$holder"; return 0; }
  if [[ ! $mt =~ ^[0-9]+$ ]] || (($(date +%s) - mt < e2e_lock_grace)); then echo starting; fi
  return 0
}

# e2e_lock_alive takes what e2e_lock_holder printed, and a pid that doesnt count, and succeeds when that holder is a live run
e2e_lock_alive() {
  [[ $1 == starting ]] && return 0
  [[ -n $1 && $1 != "${2:-}" ]] && kill -0 "$1" 2>/dev/null
}

# e2e_unlock gives the lock back, called by the cleanup of the script that took it, and only while this run holds it
e2e_unlock() {
  if [[ -n ${e2e_lock_dir:-} ]] && [[ $(cat "$e2e_lock_dir/pid" 2>/dev/null || true) == "$$" ]]; then
    rm -rf "$e2e_lock_dir"
  fi
  e2e_lock_dir=""
}

# every test kind cluster is made by e2e_kind_create, which caps each node container's CPU and memory, so a test never races another for the host
# the host holds E2E_KIND_SLOTS (3) slots, each E2E_KIND_SLOT_CPUS (1.2) CPUs and E2E_KIND_SLOT_MEMORY (4.5g): on the Studio, 2 for v0.7.1 gate lanes
# and 1 for foundation work; the Colima VM's containers are bound at 5.5 CPUs and 22400Mi, its standing clusters capped at 1.8 CPUs and 7.6 GiB,
# so three slots take 3.6 CPUs and 13.5 GiB of the 3.7 and 14.3 GiB left
# a cluster takes the slots its caps need, most one; a slot is held while the run that took it lives, or while its cluster is still up
# the caps per node come from kind.sh runs on the Studio (12-31, docker stats every few seconds): a worker peaked at 1.9 GiB under its cap,
# a control plane at 1.6 GiB, both near 0.2 CPUs on average with peaks near 2; the caps are the peak x 1.25 at least, the x 1.15 more
# the rule adds doesnt fit three slots in the bound; CPU only slows a node, so it is sized for the average with room;
# a one-node cluster gets the whole slot, Istio's peaked at 1.1 GiB and sd-access's at 790 MiB
# a call sets the caps for itself with the variables named
e2e_kind_defaults() {
  local one=${1:-}
  e2e_kind_slot_cpus=${E2E_KIND_SLOT_CPUS:-1.2}
  e2e_kind_slot_memory=${E2E_KIND_SLOT_MEMORY:-4.5g}
  e2e_kind_slots=${E2E_KIND_SLOTS:-3}
  e2e_kind_slots_dir=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/locks/kind-slots
  if [[ -n $one ]]; then
    e2e_kind_cp_cpus=${E2E_KIND_CP_CPUS:-$e2e_kind_slot_cpus}
    e2e_kind_cp_memory=${E2E_KIND_CP_MEMORY:-$e2e_kind_slot_memory}
  else
    e2e_kind_cp_cpus=${E2E_KIND_CP_CPUS:-0.7}
    e2e_kind_cp_memory=${E2E_KIND_CP_MEMORY:-2g}
  fi
  e2e_kind_worker_cpus=${E2E_KIND_WORKER_CPUS:-0.5}
  e2e_kind_worker_memory=${E2E_KIND_WORKER_MEMORY:-2.5g}
}

# e2e_bytes takes a size like 512m, 2g, 2560m, 1.5GiB or a byte count and prints it in bytes
e2e_bytes() {
  awk -v s="$1" 'BEGIN {
    n = s + 0; u = tolower(s); sub(/^[0-9.]+/, "", u); sub(/i?b$/, "", u)
    f = (u == "" ? 1 : u == "k" ? 1024 : u == "m" ? 1048576 : u == "g" ? 1073741824 : -1)
    if (f < 0 || n <= 0) exit 1
    printf "%.0f\n", n * f }'
}

# e2e_nanocpus takes a CPU count like 1.5 and prints it in the billionths docker counts in
e2e_nanocpus() { awk -v c="$1" 'BEGIN { if (c + 0 <= 0) exit 1; printf "%.0f\n", c * 1e9 }'; }

# e2e_kind_slots_dir is the folder of the slots, one folder each, slot-1 to slot-N, with the pid of the run that holds it and the cluster it holds
# e2e_kind_defaults sets it, read when a cluster is made, like e2e_lock's folder

# e2e_kind_slot_held takes a slot folder and succeeds when it is held: its run lives, its cluster is still up, or it was made in the last e2e_lock_grace seconds
e2e_kind_slot_held() {
  local pid cluster mt
  [[ -d $1 ]] || return 1
  pid=$(cat "$1/pid" 2>/dev/null || true)
  cluster=$(cat "$1/cluster" 2>/dev/null || true)
  [[ -n $pid ]] && kill -0 "$pid" 2>/dev/null && return 0
  [[ -n $cluster && -n $(docker ps -aq --filter "label=io.x-k8s.kind.cluster=$cluster" 2>/dev/null) ]] && return 0
  if [[ -z $pid ]]; then
    mt=$(stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || echo 0)
    (($(date +%s) - mt < e2e_lock_grace)) && return 0
  fi
  return 1
}

# e2e_kind_mutex takes the short lock every slot change holds, and takes over one whose run has ended
# a takeover holds .mutex.takeover, made by one e2e_mkdir_once, and reads the holder again under it, so of two takers of a stale lock
# only one moves it away and makes the new one; a .takeover left by a taker that died is renamed away by one taker, then retried
e2e_kind_mutex() {
  local m=$e2e_kind_slots_dir/.mutex t holder
  t=$m.takeover
  mkdir -p "$e2e_kind_slots_dir"
  if e2e_mkdir_once "$m"; then e2e_lock_pid "$m"; return 0; fi
  holder=$(e2e_lock_holder "$m")
  e2e_lock_alive "$holder" && return 1
  # E2E_KIND_MUTEX_PAUSE holds the window between reading the holder dead and taking over open, for the race test
  [[ -z ${E2E_KIND_MUTEX_PAUSE:-} ]] || sleep "$E2E_KIND_MUTEX_PAUSE"
  if ! e2e_mkdir_once "$t"; then
    holder=$(e2e_lock_holder "$t")
    if ! e2e_lock_alive "$holder" && mv "$t" "$t.stale.$$" 2>/dev/null; then rm -rf "$t.stale.$$"; fi
    return 1
  fi
  e2e_lock_pid "$t"
  # another taker may have finished a takeover first
  holder=$(e2e_lock_holder "$m")
  if e2e_lock_alive "$holder"; then rm -rf "$t"; return 1; fi
  if mv "$m" "$m.stale.$$" 2>/dev/null; then rm -rf "$m.stale.$$"; fi
  if ! e2e_mkdir_once "$m"; then rm -rf "$t"; return 1; fi
  # the pid goes in before the takeover folder goes, so no reader finds the new lock without either
  e2e_lock_pid "$m"
  rm -rf "$t"
}
e2e_kind_unmutex() { [[ $(cat "$e2e_kind_slots_dir/.mutex/pid" 2>/dev/null) == "$$" ]] && rm -rf "$e2e_kind_slots_dir/.mutex"; return 0; }

# e2e_kind_take takes a cluster name, the slots it needs and the slots the run wants in all, and holds them all or none
# slots the run already took and hasnt given a cluster count first, so a restore run takes both of its slots at its first create
# it prints why not when it cant
e2e_kind_take() {
  local cl=$1 need=$2 want=$3 i d mine="" free="" n=0 take
  for ((i = 1; i <= e2e_kind_slots; i++)); do
    d=$e2e_kind_slots_dir/slot-$i
    if e2e_kind_slot_held "$d"; then
      [[ $(cat "$d/pid" 2>/dev/null) == "$$" && ! -s $d/cluster ]] && mine+=" $d"
    else
      free+=" $d"
    fi
  done
  for d in $mine; do n=$((n + 1)); done
  take=$((want > need ? want : need))
  take=$((take - n))
  ((take < 0)) && take=0
  if (($(wc -w <<<"$free") < take)); then
    echo "$(($(wc -w <<<"$free"))) of $e2e_kind_slots slots free, it needs $take more"
    return 1
  fi
  for d in $free; do
    ((take > 0)) || break
    rm -rf "$d"
    mkdir -p "$d"
    e2e_lock_pid "$d"
    mine+=" $d"
    take=$((take - 1))
  done
  n=0
  for d in $mine; do
    ((n < need)) || break
    echo "$cl" >"$d/cluster"
    n=$((n + 1))
  done
}

# e2e_kind_cap takes a cluster name and caps each of its node containers not capped yet, the control plane by its role label
e2e_kind_cap() {
  local n role c m
  for n in $(docker ps -q --filter "label=io.x-k8s.kind.cluster=$1"); do
    read -r c m role < <(docker inspect -f '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{index .Config.Labels "io.x-k8s.kind.role"}}' "$n")
    ((c > 0 && m > 0)) && continue
    if [[ $role == control-plane ]]; then
      docker update --cpus "$e2e_kind_cp_cpus" --memory "$e2e_kind_cp_memory" --memory-swap "$e2e_kind_cp_memory" "$n" >/dev/null || return 1
    else
      docker update --cpus "$e2e_kind_worker_cpus" --memory "$e2e_kind_worker_memory" --memory-swap "$e2e_kind_worker_memory" "$n" >/dev/null || return 1
    fi
  done
}

# e2e_kind_reserve takes a cluster name and sets each node's kubelet system-reserved memory, so the pods' allocatable, and the cgroup kubelet
# holds them in, ends E2E_KIND_NODE_RESERVE (512m) under the node's cap; kubelet reads the VM's memory as the node's, so without it the scheduler
# packs pods past the cap and the kernel kills in the node, kubelet or etcd as likely as a pod; with it the pods run out first
e2e_kind_reserve() {
  local n total cap role reserve mi
  total=$(docker info --format '{{.MemTotal}}' 2>/dev/null) || return 1
  [[ $total =~ ^[0-9]+$ ]] || return 1
  reserve=$(e2e_bytes "${E2E_KIND_NODE_RESERVE:-512m}") || return 1
  for n in $(docker ps -q --filter "label=io.x-k8s.kind.cluster=$1"); do
    read -r _ cap role < <(docker inspect -f '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{index .Config.Labels "io.x-k8s.kind.role"}}' "$n")
    ((cap > reserve && total > cap)) || return 1
    mi=$(((total - cap + reserve) / 1048576))
    # kubelet restarts with it and is healthy again in a few seconds; the pods keep running through it
    docker exec "$n" sh -c 'f=/var/lib/kubelet/config.yaml
      grep -q "^systemReserved:" "$f" || printf "systemReserved:\n  memory: %sMi\n" "$1" >>"$f"
      systemctl restart kubelet
      i=0
      until curl -sf http://127.0.0.1:10248/healthz >/dev/null; do i=$((i + 1)); [ "$i" -lt 60 ] || exit 1; sleep 1; done' sh "$mi" || return 1
  done
}

# e2e_kind_capped takes a cluster name and succeeds when it has nodes and every one has a CPU and a memory cap, with no swap past it
e2e_kind_capped() {
  local n c m s any=""
  for n in $(docker ps -aq --filter "label=io.x-k8s.kind.cluster=$1"); do
    read -r c m s < <(docker inspect -f '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}}' "$n")
    ((c > 0 && m > 0 && s == m)) || return 1
    any=1
  done
  [[ -n $any ]]
}

# E2E_CAPS_STRICT=1 makes an uncapped node or a pod that isn't Guaranteed fail the run, and caps_test.go fail on what it finds;
# until v0.7.1 tags they are warnings, so gate pull requests open now aren't turned red, then the default turns strict
e2e_caps_strict=${E2E_CAPS_STRICT:-}
[[ $e2e_caps_strict == 1 ]] || e2e_caps_strict=""

# e2e_caps_check takes a description and a check, e2e_guaranteed or e2e_kind_capped, and runs it through the caller's check when strict,
# else prints a warning when it fails
e2e_caps_check() {
  local what=$1 out
  shift
  if [[ -n $e2e_caps_strict ]]; then check "$what" "$@"; return; fi
  out=$("$@" 2>&1) || say "WARNING, not yet a failure: $what: ${out:-it failed}"
  return 0
}

# e2e_guaranteed takes a context and namespaces and succeeds when they have pods and every one is Guaranteed,
# the QoS class the API server gives a pod only when each container's CPU and memory requests equal its limits; it prints the others
e2e_guaranteed() {
  local ctx=$1 ns out bad="" any=""
  shift
  for ns in "$@"; do
    out=$(kubectl --context "$ctx" --request-timeout=60s -n "$ns" get pods -o jsonpath='{range .items[*]}{.metadata.name} {.status.qosClass}{"\n"}{end}') || return 1
    [[ -n $out ]] && any=1
    bad+=$(awk -v ns="$ns" '$2 != "Guaranteed" {printf "%s/%s is %s\n", ns, $1, $2}' <<<"$out")
  done
  [[ -n $bad ]] && printf '%s\n' "$bad"
  [[ -n $any && -z $bad ]]
}

# e2e_kind_create takes the arguments of kind create cluster, which must name the cluster with --name, and makes it with every node capped
# it takes the slots the caps need first, all at once, E2E_KIND_RUN_SLOTS of them when the run makes more than one cluster, like a restore run,
# waiting up to E2E_KIND_ROOM_SECONDS (1800) for them, and fails at once when the caps need more slots than the host has
# kind create runs in the foreground, so ctrl-c stops it, while a helper caps each node the moment its container appears
# its messages go to stderr, which callers keep when they hide the output of kind
e2e_kind_create() {
  local kname="" kconfig="" a prev="" cps=0 workers=0 need_c need_m slot_c slot_m need deadline why said="" rc=0 capper
  for a in "$@"; do
    [[ $prev == --name ]] && kname=$a
    [[ $prev == --config ]] && kconfig=$a
    prev=$a
  done
  [[ -n $kname ]] || { say "e2e_kind_create needs --name" >&2; return 1; }
  if [[ -n $kconfig ]]; then
    cps=$(grep -cE '^[[:space:]]*-[[:space:]]*role:[[:space:]]*control-plane' "$kconfig" || true)
    workers=$(grep -cE '^[[:space:]]*-[[:space:]]*role:[[:space:]]*worker' "$kconfig" || true)
  fi
  ((cps + workers > 0)) || cps=1
  if ((cps + workers == 1)); then e2e_kind_defaults one; else e2e_kind_defaults; fi
  need_c=$((cps * $(e2e_nanocpus "$e2e_kind_cp_cpus") + workers * $(e2e_nanocpus "$e2e_kind_worker_cpus")))
  need_m=$((cps * $(e2e_bytes "$e2e_kind_cp_memory") + workers * $(e2e_bytes "$e2e_kind_worker_memory")))
  slot_c=$(e2e_nanocpus "$e2e_kind_slot_cpus")
  slot_m=$(e2e_bytes "$e2e_kind_slot_memory")
  need=$(((need_c + slot_c - 1) / slot_c))
  (((need_m + slot_m - 1) / slot_m > need)) && need=$(((need_m + slot_m - 1) / slot_m))
  if ((need > e2e_kind_slots || ${E2E_KIND_RUN_SLOTS:-0} > e2e_kind_slots)); then
    say "REFUSED: kind cluster $kname needs $need of the $e2e_kind_slots slots, run ${E2E_KIND_RUN_SLOTS:-$need}, more than the host has" >&2
    return 1
  fi
  deadline=$(($(date +%s) + ${E2E_KIND_ROOM_SECONDS:-1800}))
  while :; do
    if e2e_kind_mutex; then
      why=$(e2e_kind_take "$kname" "$need" "${E2E_KIND_RUN_SLOTS:-$need}") && { e2e_kind_unmutex; break; }
      e2e_kind_unmutex
    else
      why="another run is taking slots"
    fi
    if (($(date +%s) >= deadline)); then
      say "no slot for kind cluster $kname after ${E2E_KIND_ROOM_SECONDS:-1800}s: $why" >&2
      return 1
    fi
    [[ -n $said ]] || say "waiting for a slot for kind cluster $kname: $why" >&2
    said=1
    sleep 15
  done
  # the helper ends when told, or when the run is gone
  (while kill -0 $$ 2>/dev/null; do e2e_kind_cap "$kname" >/dev/null 2>&1 || true; sleep 1; done) &
  capper=$!
  kind create cluster "$@" || rc=$?
  kill "$capper" 2>/dev/null
  wait "$capper" 2>/dev/null || true
  if ((rc == 0)); then
    if ! { e2e_kind_cap "$kname" && e2e_kind_capped "$kname"; }; then
      if [[ -n $e2e_caps_strict ]]; then
        say "REFUSED: kind cluster $kname: a node couldnt be capped" >&2
        rc=1
      else
        say "WARNING, not yet a failure: kind cluster $kname: a node couldnt be capped" >&2
      fi
    fi
    if ((rc == 0)) && ! e2e_kind_reserve "$kname"; then
      if [[ -n $e2e_caps_strict ]]; then
        say "REFUSED: kind cluster $kname: a node's kubelet reserve couldnt be set" >&2
        rc=1
      else
        say "WARNING, not yet a failure: kind cluster $kname: a node's kubelet reserve couldnt be set" >&2
      fi
    fi
  fi
  return "$rc"
}

# e2e_claim takes a run id, a cloud and a cluster name, and says the cluster is this run's, so the backstop doesnt alarm on it
# a claim is one file per cluster holding this run's pid, its id and a heartbeat, so one run never covers another's cluster
# a helper renews the heartbeat every minute while the run lives, so a crashed run's claim goes stale and the backstop alarms again
e2e_claim() {
  local f id=$1 helper
  f=$(e2e_claim_file "$2" "$3")
  mkdir -p "$(dirname "$f")"
  e2e_claim_beat "$f" "$id"
  (
    while sleep "${E2E_CLAIM_BEAT:-60}" || true; do
      # stopping once the run has ended, or the claim was given back or taken by another run
      kill -0 $$ 2>/dev/null || exit 0
      [[ $(cat "$f" 2>/dev/null || true) == "$$ "* ]] || exit 0
      e2e_claim_beat "$f" "$id" || true
    done
  ) </dev/null >/dev/null 2>&1 &
  helper=$!
  # the watchdog's stop of the run spares the helper, since the cluster is still the run's while the cleanup deletes it
  e2e_spare "$helper"
  e2e_claimed+=("$f:$helper")
}
e2e_claimed=()

# e2e_claim_file takes a cloud and a cluster name and prints the path of its claim
e2e_claim_file() { echo "${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/claims/$1.$2"; }

# e2e_claim_beat takes a claim file and a run id and writes the claim with the time now, by a temporary file and a rename
e2e_claim_beat() {
  echo "$$ $2 $(date +%s)" >"$1.$$.tmp" && mv -f "$1.$$.tmp" "$1"
}

# e2e_claimed_by_run takes a cloud, a cluster name and the seconds a heartbeat stays good, and succeeds when a live run claims the cluster
# a heartbeat that old, unreadable or more than 5 minutes ahead of the clock protects nothing
e2e_claimed_by_run() {
  local holder id beat rest age
  { read -r holder id beat rest <"$(e2e_claim_file "$1" "$2")"; } 2>/dev/null || return 1
  [[ $holder =~ ^[1-9][0-9]*$ && -n $id && $beat =~ ^[0-9]{1,12}$ && -z $rest ]] || return 1
  age=$(($(date +%s) - 10#$beat))
  ((age >= -300 && age < $3)) && kill -0 "$holder" 2>/dev/null
}

# e2e_unclaim gives back every claim of this run, called by the cleanup, a claim another run has since taken is left
e2e_unclaim() {
  local c f
  for c in ${e2e_claimed[@]+"${e2e_claimed[@]}"}; do
    f=${c%:*}
    # waiting on the helper here keeps bash from printing that it ended
    { kill "${c##*:}" && wait "${c##*:}"; } 2>/dev/null || true
    if [[ $(cat "$f" 2>/dev/null || true) == "$$ "* ]]; then rm -f "$f"; fi
  done
  e2e_claimed=()
}

# e2e_spare_file holds the process ids of the helpers a cleanup still needs, one a line, which the watchdog spares, see e2e_spare
e2e_spare_file=${TMPDIR:-/tmp}/sd-e2e-spare.$$

# e2e_spare takes the process id of a helper the cleanup still needs, like caffeinate, and keeps it from the watchdog's stop of the run,
# the watchdog reads the file when it fires, so a helper started after it is spared too, and the cleanup removes the file
e2e_spare() {
  echo "$1" >>"$e2e_spare_file"
}

# e2e_stay_awake keeps the Mac awake while the run lives, since traps dont run while it sleeps and a cluster bills on
# its process id is e2e_awake_pid, which the watchdog spares, so the Mac stays awake through the cleanup
e2e_stay_awake() {
  if command -v caffeinate >/dev/null; then
    caffeinate -dims -w $$ 2>/dev/null &
    e2e_awake_pid=$!
    e2e_spare "$e2e_awake_pid"
  fi
  return 0
}

# e2e_traps sets the traps of a run, an EXIT trap calling the cleanup it names, and INT and TERM recording the signal before exiting
# the cleanup reads e2e_signal, so ctrl-c skips the 15-minute minimum and goes straight to deleting
e2e_traps() {
  e2e_signal=""
  # the EXIT trap ignores INT and TERM first, so a signal in the cleanup's first lines cant end the run with no cleanup,
  # and hands the cleanup the status the run exited with, which local rc=$? reads
  # e2e_shielded tells e2e_timed, here and in the scripts the cleanup runs, that ctrl-c is ignored, and a spare file no watchdog reads goes here
  # shellcheck disable=SC2064
  # the if keeps set -e from ending the trap on a failed status, and in either branch the cleanup starts with that status as its $?
  trap "e2e_exit_rc=\$?; trap '' INT TERM; export e2e_shielded=1; [[ -n \${e2e_watchdog_pid:-} ]] || rm -f \"\$e2e_spare_file\"; if (exit \$e2e_exit_rc); then $1; else $1; fi" EXIT
  trap 'e2e_signal=INT; exit 130' INT
  trap 'e2e_signal=TERM; exit 143' TERM
}

# e2e_rc takes the status an EXIT trap starts with and prints the status the script exits with
# bash 3.2, which macOS ships, starts the EXIT trap with status 0 when set -u stops a script under set -e, so a crashed run would pass
# so every script sets e2e_done=1 as its last line, and a status of 0 without it means the run stopped early and becomes 1
# every cleanup on an EXIT trap starts with local rc=$? and rc=$(e2e_rc "$rc"), and ends with exit "$rc"
e2e_rc() {
  if [[ $1 == 0 && ${e2e_done:-} != 1 ]]; then
    echo "the run stopped before its end, likely on an unset variable" >&2
    echo 1
  else
    echo "$1"
  fi
}

# e2e_cleanup_begins is the first line of every cleanup, it ignores ctrl-c from here on so a second one cant skip the deletes
# it turns set -e off, since one failed step of a cleanup must never stop the deletes after it
e2e_cleanup_begins() {
  set +e
  trap - EXIT
  trap '' INT TERM
  export e2e_shielded=1
  if [[ -n ${e2e_watchdog_pid:-} ]]; then kill -TERM "$e2e_watchdog_pid" 2>/dev/null; e2e_watchdog_pid=""; fi
  rm -f "$e2e_spare_file"
  # the watchdog no longer bounds the run, so every cloud call of the cleanup gets a deadline of its own, see e2e_bound_clis
  e2e_bound_clis "${e2e_cli_limit:-3600}"
  say "cleaning up, ctrl-c is ignored until it ends so nothing is left billing"
}

# e2e_api_host takes a context and prints the host name of its API server
e2e_api_host() {
  kubectl config view --minify --context "$1" -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null | sed -E 's#^https?://##; s#[:/].*$##'
}

# e2e_eks_nlb_class takes an EKS context and prints the load balancer class of an NLB the cluster serves, and fails when it cant be read
# EKS Auto Mode, the per-run cluster of cluster.sh, serves eks.amazonaws.com/nlb, a cluster with a managed node group and the AWS Load Balancer
# Controller, like the standing fixture sd-aws-fixture-eks, serves service.k8s.aws/nlb, a class nothing serves leaves the Service pending, no NLB built
# the controller's TargetGroupBinding CRD, with no Auto Mode NodeClass CRD, tells the second
e2e_eks_nlb_class() {
  local auto lbc
  auto=$(kubectl --context "$1" --request-timeout=20s get crd nodeclasses.eks.amazonaws.com --ignore-not-found -o name) || return 1
  lbc=$(kubectl --context "$1" --request-timeout=20s get crd targetgroupbindings.elbv2.k8s.aws --ignore-not-found -o name) || return 1
  if [[ -z $auto && -n $lbc ]]; then echo service.k8s.aws/nlb; else echo eks.amazonaws.com/nlb; fi
}

# e2e_eks_ebs_provisioner takes an EKS context and prints the EBS provisioner the cluster runs, the one whose CSIDriver it has
# EKS Auto Mode runs ebs.csi.eks.amazonaws.com, a cluster with a managed node group and the EBS CSI driver, like the standing fixture
# sd-aws-fixture-eks, runs ebs.csi.aws.com, it never guesses, so it fails when a CSIDriver cant be read, when the cluster has neither,
# and when it has both, since then which one serves the run's nodes cant be told
e2e_eks_ebs_provisioner() {
  local d out all found=()
  for d in ebs.csi.aws.com ebs.csi.eks.amazonaws.com; do
    out=$(kubectl --context "$1" --request-timeout=20s get csidriver "$d" --ignore-not-found -o name) || { say "couldn't read the CSIDriver $d of $1"; return 1; }
    [[ -z $out ]] || found+=("$d")
  done
  case ${#found[@]} in
    1) echo "${found[0]}" ;;
    0)
      all=$(kubectl --context "$1" --request-timeout=20s get csidriver -o name 2>/dev/null | sed 's|.*/||' | tr '\n' ' ') || all=""
      say "$1 has no EBS CSIDriver, neither ebs.csi.aws.com nor ebs.csi.eks.amazonaws.com, the CSIDrivers it has are: ${all:-none}"
      say "a per-run EKS Auto Mode cluster may not show ebs.csi.eks.amazonaws.com as a CSIDriver object, if so the provisioner can't be read from it, so no claim of the run would be bound"
      return 1 ;;
    *) say "$1 has both EBS CSIDrivers, so which one serves the run's nodes can't be told"; return 1 ;;
  esac
}

# e2e_claims_bound takes a context, a namespace and claim names, and succeeds when each of them is Bound
e2e_claims_bound() {
  local ctx=$1 ns=$2 c phase
  shift 2
  for c in "$@"; do
    phase=$(kubectl --context "$ctx" --request-timeout=20s -n "$ns" get pvc "$c" -o jsonpath='{.status.phase}') || return 1
    [[ $phase == Bound ]] || return 1
  done
}

# e2e_read takes a pattern of the errors that say the thing doesnt exist, empty for a list, and a command that reads a cloud
# it prints what the read prints and returns 0, returns 3 when the cloud says the thing doesnt exist, and 1 when it cant be read,
# so a failed read never passes as gone or as an empty list, any other error is tried again within e2e_deadline's limit,
# except one no retry fixes, see e2e_fatal, and the last error is printed in full
e2e_read() {
  local gone=$1 end left pause=${E2E_RETRY_FIRST_PAUSE:-5} err out
  shift
  end=$(( $(date +%s) + ${E2E_CLI_DEADLINE:-120} ))
  err=$(mktemp)
  while :; do
    left=$((end - $(date +%s)))
    if out=$(E2E_CLI_DEADLINE=$((left > 0 ? left : 1)) e2e_deadline "$@" 2>"$err"); then
      cat "$err" >&2
      rm -f "$err"
      [[ -z $out ]] || printf '%s\n' "$out"
      return 0
    fi
    if [[ -n $gone ]] && grep -qE "$gone" "$err"; then
      rm -f "$err"
      return 3
    fi
    if grep -qiE "$e2e_fatal" "$err" || (( $(date +%s) + pause >= end )); then break; fi
    sleep "$pause"
    pause=$((pause * 2 > 30 ? 30 : pause * 2))
  done
  cat "$err" >&2
  rm -f "$err"
  return 1
}

# e2e_none_left takes a pattern, empty for every line, and a command that lists what a cleanup may have left, and succeeds only when the list
# was read and no line of it matches, it prints the lines that match and returns 1, and returns 2 when the list cant be read,
# so a failed read, like kubectl losing the API server, never passes as nothing left
e2e_none_left() {
  local pattern=$1 out rc=0
  shift
  out=$("$@") || { say "couldn't read what is left: $(printf '%s ' "$@" | cut -c1-100)"; return 2; }
  if [[ -n $pattern ]]; then
    out=$(grep -E "$pattern" <<<"$out") || rc=$?
    ((rc <= 1)) || return 2
  fi
  [[ -n $out ]] || return 0
  printf '%s\n' "$out"
  return 1
}

# e2e_deadline takes a command and runs it with a wall-clock limit of E2E_CLI_DEADLINE seconds, 120 by default, so a hung cloud call
# can't hold the run, the command fails when the limit cuts it, and it fails before running it when neither timeout nor gtimeout is there
# timeout runs a program in a process of its own, so a shell function, which only a test's stand-in for a cloud CLI is, runs as it is
e2e_deadline() {
  if [[ $(type -t "$1") == function ]]; then "$@"; return; fi
  e2e_timed "$@"
}

# e2e_tree_runner is perl that takes a limit in seconds and a program, runs the program and, at the limit or on a TERM, stops every process
# under it, with TERM, then with KILL 5 seconds later, so a helper the program started never holds the pipe a caller reads
# it keeps the deadline itself, since timeout, told of a ctrl-c, drops its deadline (BSD) or kills its child 10 seconds on (GNU, -k)
# it outlives a ctrl-c, which the program still gets from the terminal, so a program that ignores it is still cut at the limit, and then it
# exits 130, as after a ctrl-c, which retry never retries, else it exits as the program did, or 124 at the limit
# it keeps the program in the run's process group, never one of its own, which ctrl-c wouldn't reach and where a read of the terminal stops
# it, so it finds what to stop by walking the tree every second, and after a ctrl-c it stops what the walk saw, like a background helper
# of a wrapper, which ignores ctrl-c and would hold the pipe once the wrapper ends, a helper that leaves the tree within a second is missed
# shellcheck disable=SC2089 # perl, passed as one argument
e2e_tree_runner='
  use Time::HiRes qw(time alarm);
  my $limit = shift;
  # a limit of 0 would disarm the alarm and a negative one kill perl, either way the program would run with no deadline
  if ($limit !~ /^[0-9]*\.?[0-9]+$/ || $limit < 0.01) { warn "the deadline must be a number of seconds over 0, not $limit\n"; exit 125 }
  my ($int, @seen) = (0);
  sub under { map { (under($_), $_) } split " ", `pgrep -P $_[0]` }
  sub stop {
    my %all = map { $_ => 1 } under($$), @_;
    my @all = grep { kill 0, $_ } keys %all;
    kill "TERM", @all;
    for (1 .. 50) { waitpid -1, 1; last unless grep { kill 0, $_ } @all; select undef, undef, undef, 0.1 }
    kill "KILL", grep { kill 0, $_ } @all;
  }
  my $pid = fork // exit 125;
  if (!$pid) { exec { $ARGV[0] } @ARGV or do { warn "cant run $ARGV[0]: $!\n"; exit 127 } }
  $SIG{INT} = $SIG{QUIT} = sub { $int = $_[0] eq "INT" ? 130 : 131 };
  $SIG{TERM} = sub { stop(@seen); exit($int || 143) };
  my $end = time + $limit;
  # the time left is read again after each walk, which can run past the limit under load, and a wait under 10 ms counts as none left,
  # since a negative alarm kills perl, which would leave the program running, and one that rounds to 0 disarms the alarm
  sub arm {
    my $left = $end - time;
    if ($left < 0.01) { stop(@seen); exit($int || 124) }
    alarm($left < 1 ? $left : 1);
  }
  $SIG{ALRM} = sub { if (time >= $end) { stop(@seen); exit($int || 124) } @seen = under($$); arm() };
  arm();
  waitpid $pid, 0;
  my $rc = $? & 127 ? 128 + ($? & 127) : $? >> 8;
  alarm 0;
  stop(@seen) if $int;
  exit($int && $rc ? $int : $rc);
'

# e2e_seconds takes what a limit is for and the limit, and succeeds when it is a whole number of seconds over 0, else it says so and fails,
# since a limit of 0 means none to timeout and to perl's alarm, and a sleep of 0 or less ends at once
e2e_seconds() {
  [[ $2 =~ ^[0-9]+$ ]] && ((10#$2 > 0)) && return 0
  say "FAILED: $1 must be a whole number of seconds over 0, not '$2'"
  return 1
}

# e2e_timed takes a program and its arguments and runs the program with a deadline, E2E_CLI_DEADLINE seconds, else the limit e2e_bound_clis set, else 120
# it runs the program found on PATH, never a shell function of its name, so a wrapper of e2e_bound_clis can call it
# with neither timeout nor gtimeout it runs the program with no deadline and warns, since a delete that never runs leaves what it should remove,
# a run checks for them before it makes anything, see e2e_tools_ready
e2e_timed() {
  local t rc=0 limit=${E2E_CLI_DEADLINE:-${e2e_cli_limit:-120}} start
  e2e_seconds "the deadline of $1" "$limit" || return 125
  t=$(command -v timeout || command -v gtimeout) || { say "WARNING: neither timeout nor gtimeout is installed, so $1 runs with no deadline"; command "$@"; return; }
  start=$(date +%s)
  # outside a cleanup e2e_tree_runner keeps the deadline in the run's process group, so ctrl-c reaches the program, never in a cleanup,
  # where it runs under timeout in a group of its own, which a second ctrl-c never reaches and timeout stops as a whole
  if [[ -n ${e2e_shielded:-} ]]; then
    "$t" -k 10 "$limit" "$@" || rc=$?
  else
    perl -e "$e2e_tree_runner" -- "$limit" "$@" || rc=$?
  fi
  # 124 is the status of a cut, 137 of a kill after it, and 130 of a cut after a ctrl-c, but a program can exit 124 or be killed
  # by the OOM killer, so it counts as a cut only once the limit passed
  if ((rc == 124 || rc == 137 || rc == 130)) && (($(date +%s) - start >= limit)); then
    if ((rc == 130)); then
      say "FAILED: $1 was stopped at its ${limit}s deadline after a ctrl-c: $(printf '%s ' "$@" | cut -c1-100)"
    else
      say "FAILED: $1 took over ${limit}s and was stopped: $(printf '%s ' "$@" | cut -c1-100)"
    fi
  fi
  return "$rc"
}

# e2e_tools_ready takes the programs a run and its cleanup call, and fails naming each one that isn't installed, so a run checks it before it makes anything
# it always needs timeout or gtimeout, perl and pgrep, which give every cloud call its deadline, see e2e_timed, since a cleanup missing a tool
# leaves what it should delete
e2e_tools_ready() {
  local t lack=()
  command -v timeout >/dev/null || command -v gtimeout >/dev/null || lack+=("timeout or gtimeout, from coreutils")
  for t in perl pgrep "$@"; do type -P "$t" >/dev/null || lack+=("$t"); done
  ((${#lack[@]} == 0)) && return 0
  say "the run needs what isn't installed, so nothing was made: ${lack[*]}"
  return 1
}

# e2e_bound_clis takes a limit in seconds and gives every az, aws, gcloud and eksctl call of the script from here on a deadline of it, see e2e_timed,
# and every kubectl and helm call one of at least E2E_KUBE_DEADLINE, 600 by default, which their own waits, like helm's --timeout 5m, fit in,
# as shell functions of their names, so no call is left out, a call longer by design sets E2E_CLI_DEADLINE for itself
# it never replaces a function of that name, like a test's stand-in or the region wrapper of cluster.sh
e2e_bound_clis() {
  local c
  e2e_cli_limit=${1:-120}
  e2e_kube_limit=${E2E_KUBE_DEADLINE:-600}
  ((e2e_kube_limit >= e2e_cli_limit)) || e2e_kube_limit=$e2e_cli_limit
  for c in az aws gcloud eksctl; do
    [[ $(type -t "$c") == function ]] && continue
    eval "$c() { e2e_timed $c \"\$@\"; }"
  done
  for c in kubectl helm; do
    [[ $(type -t "$c") == function ]] && continue
    eval "$c() { E2E_CLI_DEADLINE=\${E2E_CLI_DEADLINE:-\$e2e_kube_limit} e2e_timed $c \"\$@\"; }"
  done
}

# e2e_bash takes the arguments of bash and runs it with the functions of e2e_bound_clis, for a generated script like RESTORE.md's steps,
# which would otherwise run its kubectl and helm with no deadline
e2e_bash() (
  for c in az aws gcloud eksctl kubectl helm e2e_timed say; do
    [[ $(type -t "$c") != function ]] || export -f "${c?}"
  done
  # shellcheck disable=SC2090 # perl, passed as one argument
  export e2e_cli_limit e2e_kube_limit e2e_tree_runner
  bash "$@"
)

# e2e_watchdog takes a number of seconds and, past it, ends the run the way a ctrl-c would, so its cleanup trap still runs the sweep and the down
# it stops what the run is waiting on first, every process under the script, since bash runs a trap only once the command it waits on ends
# e2e_cleanup_begins stops the watchdog, so it never cuts a cleanup, and the watchdog stops its own sleep with it, so nothing of it is left
# it spares itself and each helper of e2e_spare, like caffeinate, so the Mac stays awake through the cleanup
e2e_watchdog() {
  local main=$$
  e2e_seconds "the run's limit" "$1" || return 1
  (
    s=""
    trap 'kill "$s" 2>/dev/null; exit 0' TERM
    sleep "$1" &
    s=$!
    wait "$s"
    say "FAILED: the run passed its limit of $1s, stopping it, its cleanup still runs"
    # the run first, so it goes to its cleanup the moment what it waits on ends, never to its next step
    kill -TERM "$main" 2>/dev/null
    # the watchdog's own process id, which bash 3.2, which macOS ships, has no BASHPID for
    e2e_kill_tree "$main" "$(exec sh -c 'echo "$PPID"') $(tr '\n' ' ' <"$e2e_spare_file" 2>/dev/null)"
  ) &
  e2e_watchdog_pid=$!
}

# e2e_tree takes a process id and the ids of the processes to spare, separated by spaces, and prints the ids of every process under the first,
# deepest first, but the spared ones and their own
e2e_tree() {
  local c
  for c in $(pgrep -P "$1"); do
    [[ " $2 " == *" $c "* ]] && continue
    e2e_tree "$c" "$2"
    echo "$c"
  done
  return 0
}

# e2e_kill_tree takes a process id and the ids of the processes to spare, and stops every process under the first, see e2e_tree,
# with TERM, then E2E_KILL_GRACE seconds later, 10 by default, with KILL for any still going, like a shell script that defers TERM
e2e_kill_tree() {
  local pids p
  pids=$(e2e_tree "$1" "$2")
  [[ -n $pids ]] || return 0
  for p in $pids; do kill -TERM "$p" 2>/dev/null; done
  sleep "${E2E_KILL_GRACE:-10}"
  for p in $pids; do kill -KILL "$p" 2>/dev/null; done
  return 0
}

# e2e_resolves takes a host name and succeeds when it resolves, through the system resolver kubectl uses
e2e_resolves() { python3 -I -c 'import socket,sys; socket.getaddrinfo(sys.argv[1], 443)' "$1" >/dev/null 2>&1; }

# e2e_api_steady takes a context, a count and a deadline in seconds, and waits until /readyz answers that many times in a row, 5 seconds apart
# every probe goes into api-probes.txt of the run, for the diagnostics
e2e_api_steady() {
  local ctx=$1 want=$2 end streak=0
  end=$(( $(date +%s) + $3 ))
  while ((streak < want)); do
    if kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>"${e2e_keep:-/tmp}/.probe"; then
      streak=$((streak + 1))
      echo "$(date -u +%H:%M:%S) ok $streak" >>"${e2e_keep:-/tmp}/api-probes.txt"
    else
      streak=0
      echo "$(date -u +%H:%M:%S) fail $(head -1 "${e2e_keep:-/tmp}/.probe")" >>"${e2e_keep:-/tmp}/api-probes.txt"
    fi
    # checking if the deadline passed, if so the API never held steady
    if ((streak < want)) && (( $(date +%s) >= end )); then
      say "FAILED: the API of $ctx did not answer $want times in a row within $3s"
      return 1
    fi
    ((streak < want)) && sleep 5
  done
  rm -f "${e2e_keep:-/tmp}/.probe"
}

# e2e_nodes_ready takes a context and a count and succeeds when at least that many nodes are Ready
e2e_nodes_ready() {
  local n
  n=$(kubectl --context "$1" get nodes --request-timeout=20s -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' | grep -c '^True$')
  ((n >= $2))
}

# e2e_unavailable takes a context and a namespace and prints each Deployment with fewer available replicas than wanted, skipping those scaled to 0
# it fails when the API doesnt answer, so a wait on it counts a blip as not ready yet
e2e_unavailable() {
  kubectl --context "$1" -n "$2" get deployments --request-timeout=20s \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.replicas} {.status.availableReplicas}{"\n"}{end}' |
    awk '$2 != 0 && $2 != ($3 == "" ? 0 : $3) { print $1 }'
}

# e2e_all_available takes a context and a namespace and succeeds when every Deployment in it is available
e2e_all_available() {
  local out
  out=$(e2e_unavailable "$1" "$2") || return 1
  [[ -z $out ]]
}

# e2e_dns_probe takes a context and runs the probe below up to three times, 20 seconds apart, since a node seconds old
# may not answer DNS yet (EKS Auto Mode's node-local CoreDNS, seen 2026-12-23); a third failure fails the gate
e2e_dns_probe() {
  local try
  for try in 1 2 3; do
    e2e_dns_probe_once "$1" && return 0
    ((try < 3)) || return 1
    say "the DNS probe failed on try $try, trying again in 20s"
    sleep 20
  done
}

# e2e_dns_probe_once takes a context and runs a short Pod that resolves the cluster's own API service and github.com, then deletes it
# the Pod runs in default, or in the namespace E2E_PROBE_NS names, which a fixture run sets to one of its own
# it shows in-cluster DNS and egress work before anything installs, and it is gone before any export
e2e_dns_probe_once() {
  local ctx=$1 state="" pns=${E2E_PROBE_NS:-default}
  kubectl --context "$ctx" -n "$pns" delete pod sd-e2e-dns-probe --ignore-not-found --request-timeout=60s >/dev/null 2>&1 || true
  retry kube 180 -- kubectl --context "$ctx" --request-timeout=60s apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: sd-e2e-dns-probe
  namespace: $pns
spec:
  restartPolicy: Never
  containers:
  - name: probe
    image: $e2e_probe_image
    command: [sh, -c, 'nslookup kubernetes.default.svc.cluster.local && nslookup github.com']
    resources:
      requests: {cpu: 10m, memory: 16Mi}
YAML
  e2e_dns_probe_done() {
    state=$(kubectl --context "$ctx" -n "$pns" get pod sd-e2e-dns-probe --request-timeout=20s -o jsonpath='{.status.phase}')
    [[ $state == Succeeded || $state == Failed ]]
  }
  e2e_wait_until 300 "the DNS probe Pod finishing" e2e_dns_probe_done || true
  # checking if the probe resolved both names, if not its log goes to the run's folder and the gate fails
  if [[ $state != Succeeded ]]; then
    # the log and the describe of the Pod, whose events say why one is still Pending, such as an image pull or no node to run on
    { kubectl --context "$ctx" -n "$pns" logs sd-e2e-dns-probe 2>&1; echo "--- describe"
      kubectl --context "$ctx" -n "$pns" describe pod sd-e2e-dns-probe 2>&1; } >"${e2e_keep:-/tmp}/dns-probe.log" || true
    say "FAILED: in-cluster DNS or egress (pod $state), its log and describe are in ${e2e_keep:-/tmp}/dns-probe.log, its events:"
    sed -n '/^Events:/,$p' "${e2e_keep:-/tmp}/dns-probe.log" >&2
    kubectl --context "$ctx" -n "$pns" delete pod sd-e2e-dns-probe --ignore-not-found --request-timeout=60s >/dev/null 2>&1 || true
    return 1
  fi
  retry kube 120 -- kubectl --context "$ctx" --request-timeout=60s -n "$pns" delete pod sd-e2e-dns-probe --ignore-not-found >/dev/null
}

# gate_cluster_ready takes a context and the node count to expect, 0 for modes that start without nodes, and gates a fresh cluster
# it runs once, after credentials and before any load, the API name resolving, /readyz 12 times in a row, the nodes Ready,
# every kube-system Deployment available and in-cluster DNS and egress working, then records when the cluster showed ready
gate_cluster_ready() {
  local ctx=$1 want_nodes=$2 host gate_t0
  gate_t0=$(date +%s)
  say "gating $ctx: DNS, API steady, $want_nodes nodes Ready, kube-system available, in-cluster DNS"
  host=$(e2e_api_host "$ctx")
  e2e_wait_until 180 "the API name $host resolving" e2e_resolves "$host"
  e2e_api_steady "$ctx" 12 600
  # checking if nodes are expected at create, if so the gate waits for them, a mode that starts with none skips it
  if ((want_nodes > 0)); then
    e2e_wait_until 600 "$want_nodes nodes Ready" e2e_nodes_ready "$ctx" "$want_nodes"
  fi
  # checking if kube-system settles, if not its unavailable Deployments are named
  if ! e2e_wait_until 600 "every kube-system Deployment available" e2e_all_available "$ctx" kube-system; then
    say "not available in kube-system: $(e2e_unavailable "$ctx" kube-system 2>/dev/null | tr '\n' ' ')"
    return 1
  fi
  e2e_dns_probe "$ctx"
  e2e_ready_at=$(date +%s)
  say "$ctx is ready, gated in $(( e2e_ready_at - gate_t0 ))s"
}

# e2e_webhooks_down takes a context and prints each admission webhook that fails closed and has no ready endpoint or no CA bundle
# a webhook that ignores its failures, or calls a URL instead of a Service, cant block an apply, so it isnt checked
e2e_webhooks_down() {
  local ctx=$1 json svc ca ns nm ready
  json=$(kubectl --context "$ctx" get validatingwebhookconfigurations,mutatingwebhookconfigurations -o json --request-timeout=20s) || return 1
  jq -r '.items[].webhooks[]? | select(.clientConfig.service != null and (.failurePolicy // "Fail") == "Fail")
    | "\(.clientConfig.service.namespace)/\(.clientConfig.service.name) \((.clientConfig.caBundle // "") | length)"' <<<"$json" | sort -u |
    while read -r svc ca; do
      ns=${svc%%/*} nm=${svc#*/}
      ready=$(kubectl --context "$ctx" -n "$ns" get endpointslices -l "kubernetes.io/service-name=$nm" --request-timeout=20s \
        -o jsonpath='{range .items[*]}{range .endpoints[?(@.conditions.ready==true)]}{.addresses[0]}{"\n"}{end}{end}' 2>/dev/null | head -1)
      [[ -n $ready && $ca != 0 ]] || echo "$svc"
    done
}

# e2e_webhooks_ready takes a context and succeeds when no webhook that fails closed is down
e2e_webhooks_ready() {
  local down
  down=$(e2e_webhooks_down "$1") || return 1
  [[ -z $down ]]
}

# gate_api takes a context and is the light check after heavy applies and before an export, /readyz 3 times in a row and every webhook serving
gate_api() {
  local ctx=$1
  e2e_api_steady "$ctx" 3 300
  # checking if every webhook that fails closed serves, if not the ones down are named
  if ! e2e_wait_until 300 "every admission webhook serving" e2e_webhooks_ready "$ctx"; then
    say "webhooks with no ready endpoint or CA bundle: $(e2e_webhooks_down "$ctx" 2>/dev/null | tr '\n' ' ')"
    return 1
  fi
}

# phase takes a name and a command, and runs the command as that phase, printing when it started and how long it took
# it is called plainly, never in an if or ||, so set -e still stops the run inside it, and e2e_phase names the phase that failed for the cleanup
phase() {
  local phase_name=$1 phase_t0
  shift
  # e2e_phase is read by the cleanup of the script that sourced this file
  # shellcheck disable=SC2034
  e2e_phase=$phase_name
  phase_t0=$(date +%s)
  say "phase $phase_name"
  "$@"
  say "phase $phase_name done in $(( $(date +%s) - phase_t0 ))s"
  # shellcheck disable=SC2034
  e2e_phase=""
}

# diag_dump takes a phase and writes what explains a failure into diag/<phase> of the run's folder, never a Secret or Helm values
# nodes, pods everywhere, the describe of every Pod not Ready, events, Helm releases by name, webhooks and their endpoints, node use, the API probes
# a script can define diag_cloud to add the cloud's view of its cluster, its output goes to cloud.txt
diag_dump() {
  local dir=${e2e_keep:-/tmp}/diag/${1:-unnamed} ctx=${e2e_ctx:-}
  [[ -n $ctx ]] || return 0
  mkdir -p "$dir"
  say "writing diagnostics of ${1:-run} into $dir"
  {
    kubectl --context "$ctx" --request-timeout=20s get nodes -o wide
    kubectl --context "$ctx" --request-timeout=20s describe nodes
  } >"$dir/nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s get pods -A -o wide >"$dir/pods.txt" 2>&1 || true
  # describing each Pod not Running and Ready, which says why it isnt, its env shows references to Secrets, never their values
  kubectl --context "$ctx" --request-timeout=20s get pods -A --no-headers 2>/dev/null | awk '{split($3, r, "/"); if (r[1] != r[2] || ($4 != "Running" && $4 != "Completed")) print $1, $2}' |
    while read -r ns pod; do kubectl --context "$ctx" --request-timeout=20s -n "$ns" describe pod "$pod"; done >"$dir/pods-not-ready.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
  helm --kube-context "$ctx" list -A -a >"$dir/helm-releases.txt" 2>&1 || true
  {
    kubectl --context "$ctx" --request-timeout=20s get validatingwebhookconfigurations,mutatingwebhookconfigurations
    echo "webhooks down:"
    e2e_webhooks_down "$ctx"
    kubectl --context "$ctx" --request-timeout=20s get endpointslices -A
  } >"$dir/webhooks.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s top nodes >"$dir/top-nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=20s get deployments,statefulsets,daemonsets -A -o wide >"$dir/workloads.txt" 2>&1 || true
  cp "${e2e_keep:-/tmp}/api-probes.txt" "$dir/" 2>/dev/null || true
  declare -F diag_cloud >/dev/null && { diag_cloud >"$dir/cloud.txt" 2>&1 || true; }
  say "diagnostics: $(grep -c . "$dir/pods-not-ready.txt" 2>/dev/null || echo 0) lines on Pods not Ready, events in $dir/events.txt"
}

# e2e_min_uptime keeps a cluster up until 15 minutes after it showed ready (E2E_MIN_UPTIME seconds)
# a cluster that never showed ready, or a run stopped with ctrl-c, has nothing to wait for
e2e_min_uptime() {
  local left
  [[ -n ${e2e_ready_at:-} && -z ${e2e_signal:-} ]] || return 0
  left=$(( e2e_ready_at + ${E2E_MIN_UPTIME:-900} - $(date +%s) ))
  # checking if the minimum hasnt passed, if so the teardown waits it out
  if ((left > 0)); then
    say "keeping the cluster up $((left / 60 + 1)) more minutes, the 15-minute minimum after ready"
    sleep "$left"
  fi
}

# e2e_snapshot is the first step of every teardown, keeping what the cluster held before anything is deleted
# it exports every object with setdrift export, which never keeps a secret value, plus the nodes, pods and events, capped by request timeouts
e2e_snapshot() {
  local ctx=${e2e_ctx:-} dir=${e2e_keep:-/tmp}/teardown bin
  [[ -n $ctx ]] || return 0
  mkdir -p "$dir"
  # checking if the cluster answers, if not there is nothing to keep and the teardown goes on
  kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>&1 || { say "the cluster doesnt answer, no teardown snapshot"; return 0; }
  say "teardown snapshot into $dir"
  bin=${E2E_SETDRIFT_BIN:-$e2e_lib_dir/../../bin/setdrift}
  # with a deadline, E2E_SNAPSHOT_DEADLINE seconds, 900 by default, since it runs in the cleanup, which a hung export would hold
  [[ -x $bin ]] && { E2E_CLI_DEADLINE=${E2E_SNAPSHOT_DEADLINE:-900} e2e_timed "$bin" export --context "$ctx" -o "$dir/export" >"$dir/export.log" 2>&1 || true; }
  kubectl --context "$ctx" --request-timeout=30s get nodes -o wide >"$dir/nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=30s get pods -A -o wide >"$dir/pods.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=30s get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
}

# e2e_claims_and_lbs takes a context and prints the PersistentVolumes and LoadBalancer Services still in the cluster, which hold cloud disks and load balancers
e2e_claims_and_lbs() {
  kubectl --context "$1" --request-timeout=20s get pv -o name || return 1
  kubectl --context "$1" --request-timeout=20s get services -A -o json | jq -r '.items[] | select(.spec.type == "LoadBalancer") | "service/\(.metadata.namespace)/\(.metadata.name)"'
}

# e2e_drained takes a context and succeeds when no PersistentVolume or LoadBalancer Service is left
e2e_drained() {
  local left
  left=$(e2e_claims_and_lbs "$1") || return 1
  [[ -z $left ]]
}

# e2e_not_fixture takes a context and succeeds only when the kubeconfig has it and neither it nor the cluster entry it points at names a fixture,
# like setdrift-fixture, sd-aws-fixture-eks or sd-gcp-fixture-gke; anything that deletes namespaces by pattern asks it first, and a context
# it can't read is refused
e2e_not_fixture() {
  local entry
  entry=$(kubectl config view -o jsonpath="{.contexts[?(@.name==\"$1\")].context.cluster}" 2>/dev/null) || return 1
  [[ -n $entry ]] || return 1
  case "$1 $entry" in *fixture*) return 1 ;; esac
}

# e2e_installs_setdrift takes a distribution and succeeds when the session means to install SetDrift there, the only session the footprint measures:
# split steps (E2E_STEPS naming split-steps.sh), the agent step (E2E_AGENT, which only gke.sh runs), or E2E_FOOTPRINT=1 for an install by hand
# it reads what the session asked for, never the cluster, so a read that fails can't skip the measurement
e2e_installs_setdrift() {
  [[ ${E2E_STEPS:-} == *split-steps.sh || ${E2E_FOOTPRINT:-} == 1 ]] && return 0
  [[ -n ${E2E_AGENT:-} && $1 == gke ]]
}

# e2e_drain takes a context and deletes the fixtures' namespaces and every LoadBalancer Service, then waits up to 5 minutes for their disks and load balancers to go
# the cluster's own controllers delete those cloud resources while it still runs, which a cluster delete doesnt always do (GKE keeps claim disks)
# its best effort and never fails, but when the API server doesnt answer it warns and sets e2e_drain_skipped, so the caller's cloud sweep is required
e2e_drain() {
  local ctx=$1 ns svc
  e2e_drain_skipped=""
  e2e_not_fixture "$ctx" || { say "$ctx is a fixture or isn't in the kubeconfig, it isn't drained"; return 0; }
  # checking if the cluster answers, if not nothing is drained, which is said loudly, and the cloud sweep after the delete must find what it left
  if ! kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>&1; then
    # read by the caller, whose cloud sweep it makes required
    # shellcheck disable=SC2034
    e2e_drain_skipped=1
    say "WARNING: the API server of $ctx doesnt answer, so nothing was drained: the fixtures' namespaces, their claims' disks and the LoadBalancer Services' load balancers are left to the cloud sweep"
    return 0
  fi
  say "draining $ctx: the fixtures' namespaces, claims and load balancers"
  # clearing the finalizer the fixtures put on sd-apps/stuck on purpose, which would hold its namespace terminating
  kubectl --context "$ctx" --request-timeout=30s -n sd-apps patch configmap stuck --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null 2>&1 || true
  # stopping Flux and Argo CD first, so they dont make again what the drain deletes
  kubectl --context "$ctx" --request-timeout=60s delete namespace flux-system argocd --ignore-not-found --wait=false >/dev/null 2>&1 || true
  for ns in $(kubectl --context "$ctx" --request-timeout=30s get namespaces -o name 2>/dev/null | sed 's#namespace/##' | grep -E '^(sd-|podinfo)'); do
    kubectl --context "$ctx" --request-timeout=30s delete namespace "$ns" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  done
  for svc in $(kubectl --context "$ctx" --request-timeout=30s get services -A -o json 2>/dev/null | jq -r '.items[] | select(.spec.type == "LoadBalancer") | "\(.metadata.namespace)/\(.metadata.name)"'); do
    kubectl --context "$ctx" --request-timeout=30s -n "${svc%%/*}" delete service "${svc#*/}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  done
  # checking if the disks and load balancers went within 5 minutes, if not the ones left are named and the cloud sweep after the delete catches them
  e2e_wait_until "${E2E_DRAIN_SECONDS:-300}" "claims and load balancers gone" e2e_drained "$ctx" ||
    say "still there after the drain: $(e2e_claims_and_lbs "$ctx" 2>/dev/null | tr '\n' ' ')"
  return 0
}

# e2e_fetch_inputs downloads the manifests and chart populate.sh installs into the inputs cache and checks each against inputs.sha256
# it runs before any cluster exists, so no install fetches from the internet while a cluster bills, only images and Flux's podinfo source
# each download is retried on the fetch class for up to 10 minutes, so an outage of GitHub or the chart repo waits instead of failing the run
# a download lands in a .part file first, so a cut one never passes for a cached input, and CI keeps the folder in actions/cache
e2e_fetch_inputs() {
  local f
  mkdir -p "$e2e_inputs"
  [[ -s $e2e_inputs/argocd-$e2e_argocd_version.yaml ]] ||
    e2e_fetch_url "https://raw.githubusercontent.com/argoproj/argo-cd/$e2e_argocd_version/manifests/install.yaml" "argocd-$e2e_argocd_version.yaml" || return 1
  [[ -s $e2e_inputs/flux-$e2e_flux_version.yaml ]] ||
    e2e_fetch_url "https://github.com/fluxcd/flux2/releases/download/$e2e_flux_version/install.yaml" "flux-$e2e_flux_version.yaml" || return 1
  if [[ ! -s $e2e_inputs/external-secrets-$e2e_eso_chart_version.tgz ]]; then
    rm -rf "$e2e_inputs/.part.d"
    mkdir -p "$e2e_inputs/.part.d"
    retry fetch "${E2E_FETCH_SECONDS:-600}" -- helm pull external-secrets --repo https://charts.external-secrets.io \
      --version "$e2e_eso_chart_version" -d "$e2e_inputs/.part.d" >/dev/null || { rm -rf "$e2e_inputs/.part.d"; return 1; }
    mv "$e2e_inputs/.part.d/external-secrets-$e2e_eso_chart_version.tgz" "$e2e_inputs/" && rm -rf "$e2e_inputs/.part.d"
  fi
  # checking each file against its pinned digest, a mismatch stops the run before it spends anything
  (cd "$e2e_inputs" && shasum -a 256 -c "$e2e_lib_dir/inputs.sha256" >/dev/null) || {
    say "an input doesnt match test/e2e/inputs.sha256, see $e2e_inputs"
    for f in "$e2e_inputs"/*; do shasum -a 256 "$f" >&2; done
    return 1
  }
}

# e2e_fetch_url takes a URL and a file name, and downloads the URL to that name in the inputs cache, retried on the fetch class
e2e_fetch_url() {
  local fetch_url=$1 fetch_out=$e2e_inputs/$2
  rm -f "$fetch_out.part"
  retry fetch "${E2E_FETCH_SECONDS:-600}" -- curl -fsSL --retry 3 --connect-timeout 20 --max-time 300 -o "$fetch_out.part" "$fetch_url" ||
    { rm -f "$fetch_out.part"; return 1; }
  mv "$fetch_out.part" "$fetch_out"
}

# e2e_chaos_point takes a point of the run and, when E2E_CHAOS_CONTAINER names the kind control plane, pauses it for 20 seconds from here
# the call after it meets a control plane that doesnt answer, so the chaos pass of kind.sh proves the retries and gates hold
e2e_chaos_point() {
  [[ -n ${E2E_CHAOS_CONTAINER:-} ]] || return 0
  say "chaos at $1: pausing the control plane for 20s"
  docker pause "$E2E_CHAOS_CONTAINER" >/dev/null
  { sleep 20; docker unpause "$E2E_CHAOS_CONTAINER" >/dev/null 2>&1; } &
  # the watchdog spares it, so a stop of the run never leaves the control plane paused
  e2e_spare "$!"
}

# mask takes lines on stdin and prints them with subscription, tenant and account ids and IP addresses masked, line by line, for anything shown outside the run's folder
mask() {
  perl -pe 'BEGIN { $| = 1 } s/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/<id>/gi; s/\b\d{12}\b/<account>/g; s/\b(?:\d{1,3}\.){3}\d{1,3}\b/<ip>/g'
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
