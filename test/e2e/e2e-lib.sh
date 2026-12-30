#!/usr/bin/env bash
# holds what every e2e script shares, sourced by aks.sh, gke.sh, populate.sh, cloud-run.sh, cluster.sh, restore.sh and preflight.sh
# it retries a call only on the transient errors of its class and fails at once on anything else, like quota, policy, stockout or auth
# it gates a fresh cluster before any load, keeps one folder per run, dumps diagnostics when a phase fails and tears down in order
# every global it sets starts with e2e_, and its locals never take a name a script uses, like name, context, nodes, started or config
# a local named like a global of the caller hides it from every function the caller passes in, which is how phase once broke aks.sh
# it runs on the bash 3.2 macOS ships, so no associative arrays or mapfile
#
# a script sets e2e_ctx to its kubeconfig context and e2e_keep to its folder (e2e_keep_dir makes one) before the gates and diagnostics
# what kubectl, helm and the clouds' CLIs say on stderr goes to the run's raw folder, redacted, never the terminal or a log of the run, see e2e_cli and retry
# test/e2e/redact, built from SetDrift's own pkg/redact, redacts it as it's written, and what a step wrote from stdout at the run's end, see e2e_redact_stream

# say takes a message and prints it to stderr with the UTC time, unless the script already has its own
# a cloud id in it loses its account on the way, see e2e_redact_ids below
declare -F say >/dev/null || say() { printf '==> %s  %s\n' "$(date -u +%H:%M:%S)" "$*" | e2e_redact_ids >&2; }

# the AWS CLI retries throttling and 5xx itself in adaptive mode, so aws calls need no retry of ours except our own long polls
export AWS_RETRY_MODE=${AWS_RETRY_MODE:-adaptive} AWS_MAX_ATTEMPTS=${AWS_MAX_ATTEMPTS:-10}

# e2e_fd_id prints the device and inode of what stderr is now, a terminal, a pipe or a file, GNU stat's way or BSD's
e2e_fd_id() { { stat -L -c '%d:%i' /dev/fd/9 || stat -L -f '%d:%i' /dev/fd/9; } 9>&2 2>/dev/null; }
# e2e_stderr_id is the stderr the script started with, the terminal, or the file a run's whole log goes to under nohup or CI
# e2e_cli compares a call's stderr with it to tell a bare CLI call, whose words would land there, from one whose caller sent them elsewhere
# it is a name, not a kept descriptor, so a process started in the background never holds the run's stderr open
[[ -n ${e2e_stderr_id:-} ]] || e2e_stderr_id=$(e2e_fd_id) || true

# e2e_null_id is /dev/null's, a call whose caller dropped stderr needs no redactor
e2e_null_id=$({ stat -L -c '%d:%i' /dev/null || stat -L -f '%d:%i' /dev/null; } 2>/dev/null) || true

# e2e_cli takes a CLI and its arguments and runs it, with its stderr appended to the raw folder's stderr.log when the caller left stderr
# as the script started with it, since what kubectl and the clouds' CLIs say can hold a cluster's or a cloud's values
# a caller that points stderr elsewhere, a raw file or a pipe it reads, gets the CLI's words where it asked
# wherever they go, they go through e2e_redact_stream first, so no file, variable or log holds a credential or a cloud account a CLI said
# the log names each such call and where it ran, and its exit code when it failed, failed.log beside it names the failed call alone,
# which e2e_raw_tidy shows when the run fails, the caller's own message says what a failure means
# e2e_cli_name names the call in place of the CLI, for e2e_deadline, whose CLI is timeout
e2e_cli() {
  local cli=$1 label log where rc=0 id
  local -a ps
  shift
  label=${e2e_cli_name:-${cli##*/}}
  id=$(e2e_fd_id)
  if [[ -n $id && $id == "${e2e_null_id:-}" ]]; then
    command "$cli" "$@"
    return
  fi
  # the CLI's stdout stays the caller's, through fd 3, its stderr is piped through the redactor, and its own exit code is kept
  # set +e in the pipe's own subshell keeps the status the CLI exited with, which bash 3.2 under set -e turns into 1, as a call in a || list is
  if [[ $id == "${e2e_stderr_id:-}" ]]; then
    log=$(e2e_raw_log) where=$(e2e_caller)
    echo "--- $label at $where" >>"$log"
    { { set +e; command "$cli" "$@"; } 2>&1 >&3 3>&- | e2e_redact_stream >>"$log"; ps=("${PIPESTATUS[@]}"); } 3>&1 || true
    rc=${ps[0]:-1}
    if ((rc != 0)); then
      echo "--- $label exited $rc" >>"$log"
      [[ $log == /dev/null ]] || (umask 077 && echo "$label at $where, exit $rc" >>"${log%/*}/failed.log")
    fi
    return "$rc"
  fi
  { { set +e; command "$cli" "$@"; } 2>&1 >&3 3>&- | e2e_redact_stream >&2; ps=("${PIPESTATUS[@]}"); } 3>&1 || true
  return "${ps[0]:-1}"
}

# the CLIs whose words can name a cluster's or a cloud's values run through e2e_cli, unless the script, or a test's stand-in, defined its own first
# timeout, env and xargs run the program itself, not these, so a caller of those sends stderr to a raw file of its own
declare -F kubectl >/dev/null || kubectl() { e2e_cli kubectl "$@"; }
declare -F helm >/dev/null || helm() { e2e_cli helm "$@"; }
declare -F az >/dev/null || az() { e2e_cli az "$@"; }
declare -F aws >/dev/null || aws() { e2e_cli aws "$@"; }
declare -F gcloud >/dev/null || gcloud() { e2e_cli gcloud "$@"; }
declare -F gsutil >/dev/null || gsutil() { e2e_cli gsutil "$@"; }
declare -F eksctl >/dev/null || eksctl() { e2e_cli eksctl "$@"; }
declare -F kind >/dev/null || kind() { e2e_cli kind "$@"; }

# the versions of what populate.sh installs, downloaded and checked by e2e_fetch_inputs before any cluster bills
e2e_argocd_version=v3.6.1
e2e_flux_version=v2.10.0
e2e_eso_chart_version=2.15.0
# the image of the DNS probe Pod, from registry.k8s.io, which every cloud reaches and which rate limits anonymous pulls far less than public.ecr.aws
e2e_probe_image=registry.k8s.io/e2e-test-images/busybox:1.36.1-1
e2e_inputs=${XDG_CACHE_HOME:-$HOME/.cache}/setdrift-e2e/inputs
e2e_lib_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# the errors no retry can fix, checked before any class, so a run fails at once with the full error instead of waiting out its deadline
e2e_fatal='QuotaExceeded|exceeds? (the )?quota|quota exceeded|RequestDisallowedByPolicy|disallowed by policy|ZONE_RESOURCE_POOL_EXHAUSTED|SkuNotAvailable|AllocationFailed|OverconstrainedAllocationRequest|AuthorizationFailed|InvalidAuthenticationToken|ExpiredToken|InvalidClientTokenId|AccessDenied|PERMISSION_DENIED|AADSTS|refresh token has expired|You must be logged in|Please run .az login|admission webhook .* denied the request'

# the transient errors of each class, a call is retried only when its error matches its class
e2e_transient_kube='TLS handshake timeout|connection refused|i/o timeout|no such host|connection reset|unexpected EOF|http2: client connection lost|server is currently unable to handle the request|etcdserver: (request timed out|leader changed)|Too Many Requests|failed calling webhook|no endpoints available for service|context deadline exceeded|Client\.Timeout exceeded|request canceled|the object has been modified|Internal error occurred|ServiceUnavailable|net/http: timeout|connection timed out|the server was unable to return a response|ensure CRDs are installed first|no matches for kind|the server could not find the requested resource|unable to recognize'
e2e_transient_helm="$e2e_transient_kube|failed to fetch|failed to download|could not download|another operation \(install/upgrade/rollback\) is in progress"
e2e_transient_az='\(429\)|TooManyRequests|Too Many Requests|InternalServerError|ServiceUnavailable|GatewayTimeout|BadGateway|AnotherOperationInProgress|OperationNotAllowed.*in progress|PrincipalNotFound|does not exist in the directory|No subscriptions found|RetryableError|Connection aborted|Connection reset|timed out|Max retries exceeded|RemoteDisconnected'
e2e_transient_gcloud='concurrent policy changes|operation .* (is )?(currently|already) (running|in progress)|already an operation|FAILED_PRECONDITION|code=429|\[429\]|Error 429|code=503|\[503\]|Error 503|UNAVAILABLE|Internal error|try again|Connection reset|timed out'
e2e_transient_aws='Throttling|RequestLimitExceeded|TooManyRequests|ServiceUnavailable|InternalError|InternalFailure|Could not connect to the endpoint|Read timeout|Connection was closed'
# a download of a pinned input, curl's 5xx, 429 and 408 answers and its network errors by exit code, and helm pull's, never a 404 or a bad digest
e2e_transient_fetch='returned error: (5[0-9][0-9]|429|408)|curl: \((5|6|7|16|18|28|35|52|55|56|92)\)|failed to fetch|failed to download|could not download|5[0-9][0-9] [A-Z][a-z]+|TLS handshake timeout|connection reset|connection refused|i/o timeout|no such host|unexpected EOF|Client\.Timeout exceeded'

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

# e2e_run_dir prints the run's folder, e2e_keep, or before a run has one, a folder of this process in TMPDIR, readable by the user alone
e2e_run_dir() {
  local d=${e2e_keep:-${TMPDIR:-/tmp}/setdrift-e2e-$$}
  (umask 077 && mkdir -p "$d") || return 1
  # a folder someone else made, or a link, in a shared TMPDIR is never written to
  [[ -O $d && ! -L $d ]] || return 1
  [[ -n ${e2e_keep:-} ]] || chmod 700 "$d" || return 1
  echo "$d"
}

# e2e_raw_dir prints the run's raw folder, readable by the user alone, which keeps what kubectl and the clouds' CLIs said
# that output can hold a cluster's or a cloud's values, so no terminal or printed log shows it, only the path of the file holding it
# it is raw/ in the run's folder, e2e_raw_tidy removes it when the run passed and keeps it for the failure report when it didnt
e2e_raw_dir() {
  local d
  d=$(e2e_run_dir) || return 1
  (umask 077 && mkdir -p "$d/raw") || return 1
  [[ -O $d/raw && ! -L $d/raw ]] || return 1
  chmod 700 "$d/raw" && echo "$d/raw"
}

# e2e_raw takes a name, like the command that will write it, and prints a new empty file of the raw folder, readable by the user alone
e2e_raw() {
  local d n=${1:-out}
  d=$(e2e_raw_dir) || return 1
  n=${n//[^A-Za-z0-9-]/-}
  (umask 077 && mktemp "$d/$n.XXXXXX")
}

# e2e_raw_log prints the raw folder's stderr.log, the one file the stderr of a CLI call that keeps no file of its own is appended to
# it prints /dev/null when the folder cant be made, so a CLI's words are dropped then, never shown
e2e_raw_log() {
  local d
  d=$(e2e_raw_dir) && (umask 077 && : >>"$d/stderr.log") && { echo "$d/stderr.log"; return 0; }
  echo /dev/null
}

# e2e_raw_list takes what a list holds and lines on stdin, keeps the lines in a raw file and prints how many there are and where
# for a say that names what is left or not ready, like the names of claims or Deployments a cluster holds, which are its values
e2e_raw_list() {
  local f n
  f=$(e2e_raw "${1// /-}") || { echo "some $1, the raw folder couldnt be made"; return 0; }
  cat >"$f"
  n=$(grep -c . "$f" || true)
  echo "$n $1, listed in $f"
}

# e2e_redact_ids copies stdin to stdout with the account taken out of each cloud id, an Azure id's subscription and an ARN's account number,
# for a message that names a resource by its id, whose name at the end still shows, it writes each line as it reads it
e2e_redact_ids() {
  perl -pe 'BEGIN { $| = 1 } s#/subscriptions/[^/\s\x27"]+#/subscriptions/<subscription>#gi; s#\b(arn:aws[a-z-]*:[a-z0-9-]*:[a-z0-9-]*:)\d{12}:#$1<account>:#g'
}

# e2e_sha256 prints the SHA-256 of stdin in hex, by sha256sum on Linux or shasum on macOS
e2e_sha256() {
  if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -d ' ' -f 1
}

# e2e_redactor_key prints the SHA-256 of every source the redactor is built from, with go.mod, whose go and toolchain lines name the Go it is built with, and go.sum
e2e_redactor_key() {
  (cd "$e2e_lib_dir/../.." && find pkg internal test/e2e/redact -name '*.go' ! -name '*_test.go' -type f | LC_ALL=C sort | xargs cat go.mod go.sum) 2>/dev/null | e2e_sha256
}

# e2e_redactor_ok takes a path and a key and succeeds when the path is a build of the sources of that key, by its name, a file of the user's own,
# not a link, in a folder of the user's own named for the user, which only e2e_redactor_build makes
e2e_redactor_ok() {
  local bin=$1 key=$2 dir=${1%/*}
  [[ $key =~ ^[0-9a-f]{64}$ && ${bin##*/} == "redact-$key" && ${dir##*/} == "setdrift-e2e-redactor-$(id -u)" ]] &&
    [[ -O $dir && ! -L $dir && -f $bin && ! -L $bin && -x $bin && -O $bin ]]
}

# e2e_redactor_build takes the key of the sources and prints the path of the redactor, test/e2e/redact built from SetDrift's own pkg/redact, building it when its sources changed
# it is kept in TMPDIR under the key, so a run builds it once, a step none,
# in a folder of the user's own, apart from the e2e cache, whose folders a run makes only once its checks passed
e2e_redactor_build() {
  local key=$1 root dir bin tmp
  [[ $key =~ ^[0-9a-f]{64}$ ]] || return 1
  root=$(cd "$e2e_lib_dir/../.." && pwd) || return 1
  dir=${TMPDIR:-/tmp}
  dir=${dir%/}/setdrift-e2e-redactor-$(id -u)
  bin=$dir/redact-$key
  e2e_redactor_ok "$bin" "$key" && { echo "$bin"; return 0; }
  command -v go >/dev/null || return 1
  (umask 077 && mkdir -p "$dir") || return 1
  # a folder someone else made, or a link, in a shared TMPDIR is never built into or run from
  [[ -O $dir && ! -L $dir ]] || return 1
  tmp=$(mktemp "$dir/.redact.XXXXXX") || return 1
  if (cd "$root" && go build -o "$tmp" ./test/e2e/redact) >/dev/null 2>&1 && mv -f "$tmp" "$bin"; then
    # a build of older sources goes once its a day old, a run that started on it has it open by then
    find "$dir" -name 'redact-*' ! -name "redact-$key" -mtime +1 -exec rm -f {} + 2>/dev/null || true
    echo "$bin"
    return 0
  fi
  rm -f "$tmp"
  return 1
}

# E2E_REDACTOR is the redactor's path, the build of this checkout's sources as they are now, found or made when a script sources this file and passed to every step it starts
# an E2E_REDACTOR it inherits is used only when e2e_redactor_ok finds it the build of the same sources, so a stale build or another program in its place is never run
# when it cant be built, a CLI's words are dropped, never kept as they are, and the run says so
e2e_redactor_key=$(e2e_redactor_key) || e2e_redactor_key=
if [[ -n ${E2E_REDACTOR:-} ]] && e2e_redactor_ok "$E2E_REDACTOR" "$e2e_redactor_key"; then
  :
else
  [[ -z ${E2E_REDACTOR:-} ]] || say "NOTE: E2E_REDACTOR isnt the build of this checkout's sources, so its left unused"
  E2E_REDACTOR=$(e2e_redactor_build "$e2e_redactor_key") || {
    E2E_REDACTOR=
    say "WARNING: the redactor couldnt be built, what kubectl and the clouds' CLIs say is dropped, not kept, go build ./test/e2e/redact says why"
  }
fi
unset e2e_redactor_key
export E2E_REDACTOR

# e2e_redact_stream copies stdin to stdout through the redactor, with each credential and each cloud account in it taken out, see test/e2e/redact
# it holds what it reads in memory alone and writes it once its input ends, or on a signal, never an unredacted copy on disk
# without a redactor it drops stdin and says so in one line, when there was something to drop
e2e_redact_stream() {
  local dropped
  if [[ -n ${E2E_REDACTOR:-} && -x $E2E_REDACTOR ]]; then
    "$E2E_REDACTOR"
    return
  fi
  dropped=$(cat)
  [[ -z $dropped ]] || echo "--- what was said here was dropped, the redactor couldnt be built"
}

# e2e_redact_dir takes a folder and redacts in place every text file under it, for what a run wrote there from a CLI's stdout,
# like a diagnostic dump or a kubectl logs, at the end of the run, the folder's owner alone calls it, once nothing writes there
# a file that cant be redacted, with no redactor, is removed, so no copy is ever left as it was
e2e_redact_dir() {
  [[ -d $1 && ! -L $1 && -O $1 ]] || return 0
  if [[ -n ${E2E_REDACTOR:-} && -x $E2E_REDACTOR ]]; then
    find "$1" -type f -user "$(id -u)" ! -path '*/teardown/export/*' -exec "$E2E_REDACTOR" -w {} + 2>/dev/null && return 0
  fi
  say "WARNING: the files in $1 couldnt be redacted, so theyre removed"
  find "$1" -type f -user "$(id -u)" ! -path '*/teardown/export/*' -exec rm -f {} + 2>/dev/null || true
}

# e2e_cmd_name takes a command line and prints its first word, or for an assignment like SNAP=$(...) only its name and =..., never the value
e2e_cmd_name() {
  local w=${1%% *}
  if [[ $w == [A-Za-z_]*=* ]]; then echo "${w%%=*}=..."; else echo "$w"; fi
}

# e2e_caller prints the script and line that called into this file, like aks.sh:120, for a message naming where a command ran without its arguments
e2e_caller() {
  local i=1 src
  while [[ ${BASH_SOURCE[i]:-} == "${BASH_SOURCE[0]}" ]]; do i=$((i + 1)); done
  src=${BASH_SOURCE[i]:-shell}
  echo "${src##*/}:${BASH_LINENO[i - 1]:-0}"
}

# e2e_raw_tidy takes the status a run exits with and tidies the raw folders the run made, every cleanup calls it last, right before its exit
# a run that passed removes them, since nothing reads them then, a failed one keeps them, readable by the user alone, and names them for the report
# only the process that made a folder tidies it, so a step like populate.sh writing into aks.sh's folder never removes what aks.sh still needs
# raw/ folders of earlier failed runs go once they are E2E_RAW_DAYS old, 7 by default
e2e_raw_tidy() {
  local rc=${1:-1} d=${TMPDIR:-/tmp}/setdrift-e2e-$$ root=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e} days=${E2E_RAW_DAYS:-7}
  [[ $days =~ ^[0-9]+$ ]] || days=7
  e2e_run_redact "$rc" "$d"
  e2e_raw_keep_or_remove "$rc" "$d"
  if [[ -n ${e2e_keep:-} && ${e2e_keep_owner:-} == "$$" ]]; then
    e2e_run_redact "$rc" "$e2e_keep"
    e2e_raw_keep_or_remove "$rc" "$e2e_keep/raw"
  fi
  # the raw/ folders of earlier runs, this user's alone, a folder a run still writes to is never that old
  if [[ -d $root && ! -L $root ]]; then
    find "$root" -mindepth 2 -maxdepth 2 -type d -name raw -user "$(id -u)" -mtime +"$days" -prune -exec rm -rf {} + 2>/dev/null || true
  fi
  return 0
}

# e2e_run_redact takes the run's status and a run folder this process made, and redacts what is kept in it, see e2e_redact_dir
# its diag/ and teardown/ always, its raw/ when the run failed, as a run that passed removes it
e2e_run_redact() {
  [[ -d $2 && ! -L $2 && -O $2 ]] || return 0
  e2e_redact_dir "$2/diag"
  e2e_redact_dir "$2/teardown"
  [[ $1 == 0 ]] || e2e_redact_dir "$2/raw"
}

# e2e_raw_keep_or_remove takes the run's status and a folder this process made, and removes it when the status is 0, otherwise keeps it
# readable by the user alone and says where it is, and which CLI calls failed last, by name and where they ran, from its failed.log
e2e_raw_keep_or_remove() {
  local raw=$2 last
  [[ -d $2 && ! -L $2 && -O $2 ]] || return 0
  if [[ $1 == 0 ]]; then
    rm -rf "$2"
    return 0
  fi
  chmod -R go-rwx "$2" 2>/dev/null || true
  say "the run failed, what kubectl and the clouds' CLIs said is kept in $2, readable by you alone"
  # failed.log holds a CLI's name, the script and line and its exit code, never its arguments or words, see e2e_cli
  [[ -s $raw/failed.log ]] || raw=$2/raw
  [[ -s $raw/failed.log ]] || return 0
  last=$(tail -n 1 "$raw/failed.log")
  say "the last CLI call that failed: $last, what it said is in $raw/stderr.log under --- ${last%%, exit *}"
  if (($(wc -l <"$raw/failed.log") > 1)); then
    say "the calls that failed before it, the latest last: $(tail -n 4 "$raw/failed.log" | sed '$d' | paste -sd ';' - | sed 's/;/; /g')"
  fi
}

# retry takes a class (kube, helm, az, gcloud, aws or none), a deadline in seconds, -- and a command
# it runs the command and, while its error matches the transient errors of the class, waits 5, 10, 20 then 30 seconds and runs it again
# E2E_RETRY_FIRST_PAUSE sets the first wait, the tests set it to 0
# an error that matches e2e_fatal or no transient error fails at once
# the command's stderr goes to a raw file, each try's under a line of its own, and the terminal sees only the command's name, where it ran,
# its exit code and the file's path, since that stderr can hold a cluster's or a cloud's values, its arguments arent shown for the same reason
# a call that works appends what its tries said, if anything, to the raw folder's stderr.log, a failed one keeps its own file, which its message names
# a caller that reads the error, like a create that may find the object already there, sets E2E_RETRY_STDERR=1 for the call
# and sends stderr to a raw file or a variable it never prints, retry then adds the last try's stderr to it after its own message
# stdin is kept in a raw file first, so a retried kubectl apply -f - gets its input again
# only short calls go through it, never an outer wait like helm --wait or kubectl wait, which would retry for their whole timeout
retry() {
  local cls=$1 limit=$2 pattern end attempt=0 pause=${E2E_RETRY_FIRST_PAUSE:-5} rc err try input="" what where log
  local -a ps
  shift 2
  [[ ${1:-} == -- ]] && shift
  case $cls in
    kube) pattern=$e2e_transient_kube ;;
    helm) pattern=$e2e_transient_helm ;;
    az) pattern=$e2e_transient_az ;;
    gcloud) pattern=$e2e_transient_gcloud ;;
    aws) pattern=$e2e_transient_aws ;;
    fetch) pattern=$e2e_transient_fetch ;;
    none) pattern='^$' ;;
    *) say "retry: unknown class $cls"; return 2 ;;
  esac
  what=${1##*/}
  where=$(e2e_caller)
  end=$(( $(date +%s) + limit ))
  err="" try=""
  err=$(e2e_raw "$what") && try=$(e2e_raw "$what-try") || { rm -f ${err:+"$err"}; say "FAILED: $what at $where, the raw folder for its output couldnt be made"; return 1; }
  # checking if the command reads stdin, if so its kept in a file for every attempt
  if e2e_reads_stdin "$@"; then
    input=$(e2e_raw "$what-stdin") || { rm -f "$err" "$try"; return 1; }
    cat >"$input"
  fi
  while :; do
    attempt=$((attempt + 1))
    rc=0
    # the command's stderr reaches its file through the redactor, its stdout stays the caller's, through fd 3
    if [[ -n $input ]]; then
      { { set +e; "$@"; } <"$input" 2>&1 >&3 3>&- | e2e_redact_stream >"$try"; ps=("${PIPESTATUS[@]}"); } 3>&1 || true
    else
      { { set +e; "$@"; } 2>&1 >&3 3>&- | e2e_redact_stream >"$try"; ps=("${PIPESTATUS[@]}"); } 3>&1 || true
    fi
    rc=${ps[0]:-1}
    { echo "--- $what at $where, try $attempt, exit $rc"; cat "$try"; } >>"$err"
    # checking if the command worked, if so its warnings go to stderr.log and retry is done
    if ((rc == 0)); then
      # a first try that said nothing leaves nothing, any other success keeps its tries in stderr.log, with the transient errors before it
      if ((attempt > 1)) || [[ -s $try ]]; then log=$(e2e_raw_log) && cat "$err" >>"$log"; fi
      rm -f "$err" "$try" ${input:+"$input"}
      return 0
    fi
    # checking if the error is one no retry fixes, or isnt transient for the class, or the deadline would pass, if so it fails now
    if grep -qiE "$e2e_fatal" "$try"; then
      say "$what at $where exited $rc, not retried, the error is one a retry cant fix, its output is in $err"
    elif ! grep -qE "$pattern" "$try"; then
      say "$what at $where exited $rc on try $attempt, its output is in $err"
    elif (( $(date +%s) + pause > end )); then
      say "$what at $where exited $rc on try $attempt, its deadline of ${limit}s would pass, its output is in $err"
    else
      say "a transient $cls error (try $attempt) from $what at $where, again in ${pause}s, its output is in $err, or in stderr.log beside it once a try works"
      sleep "$pause"
      pause=$((pause * 2 > 30 ? 30 : pause * 2))
      continue
    fi
    if [[ ${E2E_RETRY_STDERR:-} == 1 ]]; then cat "$try" >&2; fi
    rm -f "$try" ${input:+"$input"}
    return "$rc"
  done
}

# e2e_quiet takes a name and a command and runs it with its stdout and stderr in a raw file, through e2e_redact_stream, like a setdrift export or verify whose words
# name the cluster's objects, and prints the command's name, its exit code and the file, the caller's message says what it means
e2e_quiet() {
  local n=$1 f rc=0
  shift
  local -a ps
  f=$(e2e_raw "$n") || { say "FAILED: ${1##*/}, the raw folder for its output couldnt be made"; return 1; }
  { { set +e; "$@"; } 2>&1 | e2e_redact_stream >"$f"; ps=("${PIPESTATUS[@]}"); } || true
  rc=${ps[0]:-1}
  if ((rc == 0)); then say "${1##*/} $n passed, its output is in $f"; else say "${1##*/} $n exited $rc, its output is in $f"; fi
  return "$rc"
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

# e2e_keep_dir takes a name like aks and makes the folder the run keeps its snapshots, diagnostics and teardown snapshot in, at the start of the run
# it holds no secret values, but it names the cloud account, so it never goes into Git, and it is readable by the user alone
e2e_keep_dir() {
  e2e_keep=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}/$1-$(date -u +%Y%m%dT%H%M%SZ)
  # this process made it, so its e2e_raw_tidy tidies its raw/
  e2e_keep_owner=$$
  # readable by the user alone, since its diagnostics and raw/ hold what the cluster and the cloud said
  (umask 077 && mkdir -p "$e2e_keep") && chmod 700 "$e2e_keep"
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

# e2e_stay_awake keeps the Mac awake while the run lives, since traps dont run while it sleeps and a cluster bills on
e2e_stay_awake() {
  command -v caffeinate >/dev/null && { caffeinate -dims -w $$ & } 2>/dev/null
  return 0
}

# e2e_traps sets the traps of a run, an EXIT trap calling the cleanup it names, and INT and TERM recording the signal before exiting
# the cleanup reads e2e_signal, so ctrl-c skips the 15-minute minimum and goes straight to deleting
e2e_traps() {
  e2e_signal=""
  # shellcheck disable=SC2064
  trap "$1" EXIT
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
  if [[ -n ${e2e_watchdog_pid:-} ]]; then kill -TERM "$e2e_watchdog_pid" 2>/dev/null; e2e_watchdog_pid=""; fi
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
  auto=$(kubectl --context "$1" --request-timeout=20s get crd nodeclasses.eks.amazonaws.com --ignore-not-found -o name 2>>"$(e2e_raw_log)") || return 1
  lbc=$(kubectl --context "$1" --request-timeout=20s get crd targetgroupbindings.elbv2.k8s.aws --ignore-not-found -o name 2>>"$(e2e_raw_log)") || return 1
  if [[ -z $auto && -n $lbc ]]; then echo service.k8s.aws/nlb; else echo eks.amazonaws.com/nlb; fi
}

# e2e_eks_ebs_provisioner takes an EKS context and prints the EBS provisioner the cluster runs, the one whose CSIDriver it has
# EKS Auto Mode runs ebs.csi.eks.amazonaws.com, a cluster with a managed node group and the EBS CSI driver, like the standing fixture
# sd-aws-fixture-eks, runs ebs.csi.aws.com, it never guesses, so it fails when a CSIDriver cant be read, when the cluster has neither,
# and when it has both, since then which one serves the run's nodes cant be told
e2e_eks_ebs_provisioner() {
  local d out found=()
  for d in ebs.csi.aws.com ebs.csi.eks.amazonaws.com; do
    out=$(kubectl --context "$1" --request-timeout=20s get csidriver "$d" --ignore-not-found -o name 2>>"$(e2e_raw_log)") || { say "couldn't read the CSIDriver $d of $1"; return 1; }
    [[ -z $out ]] || found+=("$d")
  done
  case ${#found[@]} in
    1) echo "${found[0]}" ;;
    0) say "$1 has no EBS CSIDriver, neither ebs.csi.aws.com nor ebs.csi.eks.amazonaws.com, so no claim of the run would be bound"; return 1 ;;
    *) say "$1 has both EBS CSIDrivers, so which one serves the run's nodes can't be told"; return 1 ;;
  esac
}

# e2e_claims_bound takes a context, a namespace and claim names, and succeeds when each of them is Bound
e2e_claims_bound() {
  local ctx=$1 ns=$2 c phase
  shift 2
  for c in "$@"; do
    phase=$(kubectl --context "$ctx" --request-timeout=20s -n "$ns" get pvc "$c" -o jsonpath='{.status.phase}' 2>>"$(e2e_raw_log)") || return 1
    [[ $phase == Bound ]] || return 1
  done
}

# e2e_deadline takes a command and runs it with a wall-clock limit of E2E_CLI_DEADLINE seconds, 120 by default, so a hung cloud call
# can't hold the run, the command fails when the limit cuts it, and it fails before running it when neither timeout nor gtimeout is there
# timeout runs a program in a process of its own, so a shell function, which only a test's stand-in for a cloud CLI is, runs as it is
e2e_deadline() {
  local t rc=0 limit=${E2E_CLI_DEADLINE:-120}
  # a CLI e2e_cli wraps, see above, is the program on PATH, its stderr handled as e2e_cli does
  if [[ $(type -t "$1") == function && $(declare -f "$1") != *"e2e_cli $1 \"\$@\""* ]]; then "$@"; return; fi
  t=$(command -v timeout || command -v gtimeout) || { say "neither timeout nor gtimeout is installed, so $1 can't be given a deadline"; return 1; }
  if [[ $(type -t "$1") == function ]]; then e2e_cli_name=${1##*/} e2e_cli "$t" -k 10 "$limit" "$@" || rc=$?; else "$t" -k 10 "$limit" "$@" || rc=$?; fi
  # 124 is timeout's status when it stopped the command, 137 when it had to kill it
  if ((rc == 124 || rc == 137)); then say "FAILED: ${1##*/} took over ${limit}s and was stopped"; fi
  return "$rc"
}

# e2e_watchdog takes a number of seconds and, past it, ends the run the way a ctrl-c would, so its cleanup trap still runs the sweep and the down
# it stops what the run is waiting on first, every process under the script, since bash runs a trap only once the command it waits on ends
# e2e_cleanup_begins stops the watchdog, so it never cuts a cleanup
e2e_watchdog() {
  local main=$$
  (
    trap 'exit 0' TERM
    sleep "$1" &
    wait $!
    say "FAILED: the run passed its limit of $1s, stopping it, its cleanup still runs"
    kill -TERM "$main" 2>/dev/null
    # the watchdog's own process id, which bash 3.2, which macOS ships, has no BASHPID for
    e2e_kill_tree "$main" "$(exec sh -c 'echo "$PPID"')"
  ) &
  e2e_watchdog_pid=$!
}

# e2e_tree takes a process id and the id of a process to spare, and prints the ids of every process under the first, deepest first,
# but the spared one and its own
e2e_tree() {
  local c
  for c in $(pgrep -P "$1"); do
    [[ $c == "$2" ]] && continue
    e2e_tree "$c" "$2"
    echo "$c"
  done
  return 0
}

# e2e_kill_tree takes a process id and the id of a process to spare, and stops every process under the first, see e2e_tree,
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
# every probe goes into api-probes.txt of the run's raw folder, for the diagnostics, a failed one with kubectl's first line
e2e_api_steady() {
  local ctx=$1 want=$2 end streak=0 raw probe
  end=$(( $(date +%s) + $3 ))
  raw=$(e2e_raw_dir) && probe=$(e2e_raw readyz) || { say "FAILED: the raw folder for the API probes couldnt be made"; return 1; }
  (umask 077 && : >>"$raw/api-probes.txt")
  while ((streak < want)); do
    if kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>"$probe"; then
      streak=$((streak + 1))
      echo "$(date -u +%H:%M:%S) ok $streak" >>"$raw/api-probes.txt"
    else
      streak=0
      echo "$(date -u +%H:%M:%S) fail $(head -1 "$probe")" >>"$raw/api-probes.txt"
    fi
    # checking if the deadline passed, if so the API never held steady
    if ((streak < want)) && (( $(date +%s) >= end )); then
      say "FAILED: the API of $ctx did not answer $want times in a row within $3s, the probes are in $raw/api-probes.txt"
      rm -f "$probe"
      return 1
    fi
    ((streak < want)) && sleep 5
  done
  rm -f "$probe"
}

# e2e_nodes_ready takes a context and a count and succeeds when at least that many nodes are Ready
e2e_nodes_ready() {
  local n
  n=$(kubectl --context "$1" get nodes --request-timeout=20s -o jsonpath='{range .items[*]}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' 2>>"$(e2e_raw_log)" | grep -c '^True$')
  ((n >= $2))
}

# e2e_unavailable takes a context and a namespace and prints each Deployment with fewer available replicas than wanted, skipping those scaled to 0
# it fails when the API doesnt answer, so a wait on it counts a blip as not ready yet
e2e_unavailable() {
  kubectl --context "$1" -n "$2" get deployments --request-timeout=20s 2>>"$(e2e_raw_log)" \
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
  local ctx=$1 state="" pns=${E2E_PROBE_NS:-default} log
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
    state=$(kubectl --context "$ctx" -n "$pns" get pod sd-e2e-dns-probe --request-timeout=20s -o jsonpath='{.status.phase}' 2>>"$(e2e_raw_log)")
    [[ $state == Succeeded || $state == Failed ]]
  }
  e2e_wait_until 300 "the DNS probe Pod finishing" e2e_dns_probe_done || true
  # checking if the probe resolved both names, if not its log goes to the run's folder and the gate fails
  if [[ $state != Succeeded ]]; then
    # the log and the describe of the Pod, whose events say why one is still Pending, such as an image pull or no node to run on
    # they go to a raw file the terminal only names, since they hold the cluster's names and addresses
    log=$(e2e_raw dns-probe) || log=/dev/null
    { kubectl --context "$ctx" -n "$pns" logs sd-e2e-dns-probe 2>&1; echo "--- describe"
      kubectl --context "$ctx" -n "$pns" describe pod sd-e2e-dns-probe 2>&1; } >"$log" || true
    say "FAILED: in-cluster DNS or egress (pod ${state:-unread}), its log, describe and events are in $log"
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
    say "not available in kube-system: $(e2e_unavailable "$ctx" kube-system 2>/dev/null | e2e_raw_list "kube-system Deployments not available")"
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
  json=$(kubectl --context "$ctx" get validatingwebhookconfigurations,mutatingwebhookconfigurations -o json --request-timeout=20s 2>>"$(e2e_raw_log)") || return 1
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
    say "webhooks with no ready endpoint or CA bundle: $(e2e_webhooks_down "$ctx" 2>/dev/null | e2e_raw_list "webhook Services down")"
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
diag_dump() (
  # in a subshell of its own, so every file it writes is readable by the user alone, as the folders are
  umask 077
  local dir ctx=${e2e_ctx:-} k
  [[ -n $ctx ]] || return 0
  dir=$(e2e_run_dir)/diag/${1:-unnamed} || return 0
  (umask 077 && mkdir -p "$dir")
  say "writing diagnostics of ${1:-run} into $dir"
  k="kubectl --context $ctx --request-timeout=20s"
  {
    $k get nodes -o wide
    $k describe nodes
  } >"$dir/nodes.txt" 2>&1 || true
  $k get pods -A -o wide >"$dir/pods.txt" 2>&1 || true
  # describing each Pod not Running and Ready, which says why it isnt, its env shows references to Secrets, never their values
  $k get pods -A --no-headers 2>/dev/null | awk '{split($3, r, "/"); if (r[1] != r[2] || ($4 != "Running" && $4 != "Completed")) print $1, $2}' |
    while read -r ns pod; do $k -n "$ns" describe pod "$pod"; done >"$dir/pods-not-ready.txt" 2>&1 || true
  $k get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
  helm --kube-context "$ctx" list -A -a >"$dir/helm-releases.txt" 2>&1 || true
  {
    $k get validatingwebhookconfigurations,mutatingwebhookconfigurations
    echo "webhooks down:"
    e2e_webhooks_down "$ctx"
    $k get endpointslices -A
  } >"$dir/webhooks.txt" 2>&1 || true
  $k top nodes >"$dir/top-nodes.txt" 2>&1 || true
  $k get deployments,statefulsets,daemonsets -A -o wide >"$dir/workloads.txt" 2>&1 || true
  cp "$(e2e_raw_dir)/api-probes.txt" "$dir/" 2>/dev/null || true
  declare -F diag_cloud >/dev/null && { diag_cloud >"$dir/cloud.txt" 2>&1 || true; }
  say "diagnostics: $(grep -c . "$dir/pods-not-ready.txt" 2>/dev/null || echo 0) lines on Pods not Ready, events in $dir/events.txt"
)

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
e2e_snapshot() (
  # in a subshell of its own, so every file it writes is readable by the user alone, as the folders are
  umask 077
  local ctx=${e2e_ctx:-} dir bin
  [[ -n $ctx ]] || return 0
  dir=$(e2e_run_dir)/teardown || return 0
  (umask 077 && mkdir -p "$dir")
  # checking if the cluster answers, if not there is nothing to keep and the teardown goes on
  kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>&1 || { say "the cluster doesnt answer, no teardown snapshot"; return 0; }
  say "teardown snapshot into $dir"
  bin=$e2e_lib_dir/../../bin/setdrift
  [[ -x $bin ]] && { "$bin" export --context "$ctx" -o "$dir/export" >"$dir/export.log" 2>&1 || true; }
  kubectl --context "$ctx" --request-timeout=30s get nodes -o wide >"$dir/nodes.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=30s get pods -A -o wide >"$dir/pods.txt" 2>&1 || true
  kubectl --context "$ctx" --request-timeout=30s get events -A --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
)

# e2e_claims_and_lbs takes a context and prints the PersistentVolumes and LoadBalancer Services still in the cluster, which hold cloud disks and load balancers
e2e_claims_and_lbs() {
  kubectl --context "$1" --request-timeout=20s get pv -o name 2>>"$(e2e_raw_log)"
  kubectl --context "$1" --request-timeout=20s get services -A -o json 2>>"$(e2e_raw_log)" | jq -r '.items[] | select(.spec.type == "LoadBalancer") | "service/\(.metadata.namespace)/\(.metadata.name)"'
}

# e2e_drained takes a context and succeeds when no PersistentVolume or LoadBalancer Service is left
e2e_drained() {
  local left
  left=$(e2e_claims_and_lbs "$1") || return 1
  [[ -z $left ]]
}

# e2e_drain takes a context and deletes the fixtures' namespaces and every LoadBalancer Service, then waits up to 5 minutes for their disks and load balancers to go
# the cluster's own controllers delete those cloud resources while it still runs, which a cluster delete doesnt always do (GKE keeps claim disks)
e2e_drain() {
  local ctx=$1 ns svc
  kubectl --context "$ctx" get --raw /readyz --request-timeout=10s >/dev/null 2>&1 || { say "the cluster doesnt answer, nothing to drain"; return 0; }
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
    say "still there after the drain: $(e2e_claims_and_lbs "$ctx" 2>/dev/null | e2e_raw_list "claims and load balancers")"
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
}

# mask takes lines on stdin and prints them with subscription, tenant and account ids and IP addresses masked, line by line, for anything shown outside the run's folder
mask() {
  perl -pe 'BEGIN { $| = 1 } s/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/<id>/gi; s/\b\d{12}\b/<account>/g; s/\b(?:\d{1,3}\.){3}\d{1,3}\b/<ip>/g'
}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
