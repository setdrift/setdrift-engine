#!/usr/bin/env bash
# tests e2e-lib.sh without a cluster or a cloud, with stand-in commands that fail on cue
# it checks retry by class, its fast fail on errors no retry fixes, its deadline, the retried download of a pinned input, stdin kept for every try, the trap order and masking
# and that no stderr a command writes through retry reaches the terminal, only the 0600 raw file that keeps it, redacted,
# that no raw or diagnostic file keeps a credential, an AWS access key or a cloud account a CLI said, and that a failed bare call is named on exit
#
#   e2e-lib-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
export E2E_RETRY_FIRST_PAUSE=0
scratch=$(mktemp -d)
# the raw folder of a run with no e2e_keep goes under TMPDIR, so the tests keep theirs in scratch
export TMPDIR=$scratch
# cleanup deletes the scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$scratch"
  exit "$rc"
}
trap cleanup EXIT
fails=0

# expect takes a description and a command, and counts a failure when the command fails
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}

# flaky takes how many times to fail and the error to fail with, then succeeds, counting its tries in scratch/tries and keeping its stdin in scratch/input.<try>
flaky() {
  local n try
  try=$(( $(cat "$scratch/tries" 2>/dev/null || echo 0) + 1 ))
  echo "$try" >"$scratch/tries"
  n=$1
  shift
  [[ $* == *-f\ -* ]] && cat >"$scratch/input.$try"
  if ((try <= n)); then echo "$ERR" >&2; return 1; fi
  echo 'done'
}
# tries prints how many times flaky ran, and starts the count again
tries() { cat "$scratch/tries"; rm -f "$scratch/tries"; }

# a transient error of the class is retried until the command works
ERR='Unable to connect to the server: net/http: TLS handshake timeout'
expect "kube retries a TLS handshake timeout" test "$(retry kube 30 -- flaky 2 2>/dev/null)" = "done"
expect "kube tried three times" test "$(tries)" = 3

# an error that isnt transient for the class fails at once
ERR='Error from server (NotFound): deployments.apps "hello" not found'
retry kube 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: NotFound passed" && fails=$((fails + 1))
expect "kube tried NotFound once" test "$(tries)" = 1

# an error no retry fixes fails at once, even when it also matches the class
ERR='(RequestDisallowedByPolicy) Resource was disallowed by policy. ServiceUnavailable'
retry az 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: a policy deny passed" && fails=$((fails + 1))
expect "az tried a policy deny once" test "$(tries)" = 1
ERR='ZONE_RESOURCE_POOL_EXHAUSTED: try again'
retry gcloud 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: a stockout passed" && fails=$((fails + 1))
expect "gcloud tried a stockout once" test "$(tries)" = 1

# az retries what Azure says is transient, like a principal still replicating, but not a conflict on create
ERR='(PrincipalNotFound) Principal abc does not exist in the directory'
expect "az retries PrincipalNotFound" test "$(retry az 30 -- flaky 1 2>/dev/null)" = "done"
tries >/dev/null
ERR='(Conflict) The resource already exists'
retry az 30 -- flaky 5 >/dev/null 2>&1 && say "FAILED: a conflict passed" && fails=$((fails + 1))
expect "az tried a conflict once" test "$(tries)" = 1

# the deadline ends the retries, even of a transient error
ERR='TLS handshake timeout'
export E2E_RETRY_FIRST_PAUSE=1
retry kube 1 -- flaky 50 >/dev/null 2>&1 && say "FAILED: the deadline didnt stop it" && fails=$((fails + 1))
expect "the deadline stopped after at most two tries" test "$(tries)" -le 2
export E2E_RETRY_FIRST_PAUSE=0

# stdin is kept, so the second try of apply -f - gets the same input as the first
ERR='TLS handshake timeout'
printf 'kind: Namespace\nname: sd-test\n' | retry kube 30 -- flaky 1 apply -f - >/dev/null 2>&1
expect "the retried apply -f - got its input again" cmp -s "$scratch/input.1" "$scratch/input.2"
expect "and the input wasnt empty" test -s "$scratch/input.2"
tries >/dev/null
expect "e2e_reads_stdin finds -f -" e2e_reads_stdin kubectl apply -f -
expect "e2e_reads_stdin finds --filename=-" e2e_reads_stdin kubectl apply --filename=-
# not takes a command and succeeds when it fails
not() { ! "$@"; }
expect "e2e_reads_stdin skips a file" not e2e_reads_stdin kubectl apply -f x.yaml

# what a failed command writes to stderr, here a fake secret, never reaches the terminal, retry prints the file that keeps it instead
# leaky takes an exit code and writes a fake secret to stderr, then exits with it, its first try fails with a transient error when TRANSIENT is set
leaky() {
  local try
  try=$(( $(cat "$scratch/tries" 2>/dev/null || echo 0) + 1 ))
  echo "$try" >"$scratch/tries"
  echo "Error from server: token=sd-fake-secret-4f1c in the object" >&2
  if [[ -n ${TRANSIENT:-} ]] && ((try == 1)); then echo 'TLS handshake timeout' >&2; return 1; fi
  return "$1"
}
e2e_keep=$scratch/keep
mkdir -p "$e2e_keep"
leak_out=$scratch/leak.out
# kept takes nothing and succeeds when the error, its fake secret redacted, is in a raw file of the run, readable by the user alone, and the secret in none
kept() {
  local f
  f=$(grep -l 'Error from server: token=SETDRIFT_REDACTED' "$e2e_keep"/raw/* 2>/dev/null | head -1)
  [[ -n $f ]] && test "$(stat -c %a "$f" 2>/dev/null || stat -f %Lp "$f")" = 600 && ! grep -rq sd-fake-secret-4f1c "$e2e_keep/raw"
}
# raw_private takes nothing and succeeds when the raw folder is readable by the user alone
raw_private() { test "$(stat -c %a "$e2e_keep/raw" 2>/dev/null || stat -f %Lp "$e2e_keep/raw")" = 700; }
rc=0
retry kube 30 -- leaky 3 >"$leak_out" 2>&1 || rc=$?
tries >/dev/null
expect "retry fails with the command's exit code" test "$rc" = 3
expect "the fake secret of a failed command isnt printed" not grep -q sd-fake-secret "$leak_out"
expect "the failure names the command, its exit code and the raw file" grep -qE "leaky at e2e-lib-test.sh:[0-9]+ exited 3 on try 1, its output is in $e2e_keep/raw/leaky\." "$leak_out"
expect "and the raw file keeps the error for debugging, at 0600, its secret redacted" kept
expect "in a raw folder at 0700" raw_private
rm -f "$e2e_keep"/raw/*
rc=0
TRANSIENT=1 retry kube 30 -- leaky 0 >"$leak_out" 2>&1 || rc=$?
tries >/dev/null
expect "a transient error then success passes" test "$rc" = 0
expect "the fake secret of a retried command isnt printed" not grep -q sd-fake-secret "$leak_out"
expect "the transient try names the raw file" grep -q "a transient kube error (try 1) from leaky" "$leak_out"
expect "which keeps the error, its secret redacted" kept
rm -f "$e2e_keep"/raw/*
retry kube 30 -- leaky 0 >"$leak_out" 2>&1
tries >/dev/null
expect "the warnings of a command that worked arent printed" not grep -q sd-fake-secret "$leak_out"
expect "and go to stderr.log" grep -q 'Error from server: token=SETDRIFT_REDACTED' "$e2e_keep/raw/stderr.log"
expect "with the secret redacted" not grep -q sd-fake-secret-4f1c "$e2e_keep/raw/stderr.log"
rm -f "$e2e_keep"/raw/*
retry az 30 -- leaky 1 AuthorizationFailed >"$leak_out" 2>&1 || true
tries >/dev/null
expect "the command's arguments arent printed either" not grep -q AuthorizationFailed "$leak_out"
unset e2e_keep

# a run whose whole stderr goes to a file, as under nohup, a CI step or an agent's background run, keeps a CLI's words out of that file too
# the CLI is a program on PATH, called through retry, through gt_cli and bare, and its fake secret lands in the 0700 raw folder alone
mkdir -p "$scratch/leakbin" "$scratch/logged"
printf '#!/usr/bin/env bash\necho "Error from server: password=sd-fake-secret-9b2e" >&2\nexit 1\n' >"$scratch/leakbin/kubectl"
chmod +x "$scratch/leakbin/kubectl"
logged=$scratch/logged
PATH="$scratch/leakbin:$PATH" TMPDIR=$scratch "$BASH" -c '
  say() { printf "==> %s\n" "$*" >&2; }
  source "$1/e2e-lib.sh"
  source "$1/groundtruth/lib/kube.sh"
  gt_work=$2 e2e_keep=$2
  retry kube 5 -- kubectl get secret shop || true
  gt_cli kubectl get secret shop || true
  kubectl get secret shop || true
  echo done >&2
' _ "$here" "$logged" >"$scratch/nohup.log" 2>&1 || true
expect "a retry under a run logged to a file keeps the fake secret out of the log" not grep -q sd-fake-secret "$scratch/nohup.log"
expect "and the log names the command, where it ran and its raw file" grep -qE "kubectl at shell:[0-9]+ exited 1 on try 1, its output is in $logged/raw/kubectl\." "$scratch/nohup.log"
expect "a gt_cli call keeps it out of the log too, the log names cli.log" grep -q "kubectl exited 1, its output is in $logged/raw/cli.log" "$scratch/nohup.log"
expect "a bare kubectl call keeps it out of the log too" grep -q '^done$' "$scratch/nohup.log"
expect "retry's raw file keeps the error" grep -q 'Error from server: password=SETDRIFT_REDACTED' "$logged"/raw/kubectl.*
expect "cli.log keeps gt_cli's" grep -q 'Error from server: password=SETDRIFT_REDACTED' "$logged/raw/cli.log"
expect "stderr.log keeps the bare call's, under a line naming it" grep -qE -A1 '^--- kubectl at shell:[0-9]+$' "$logged/raw/stderr.log"
expect "with the error" grep -q 'Error from server: password=SETDRIFT_REDACTED' "$logged/raw/stderr.log"
expect "and no raw file keeps the secret" not grep -rq sd-fake-secret-9b2e "$logged"
# a caller that points stderr at a file of its own gets the CLI's words there, as it asked
PATH="$scratch/leakbin:$PATH" TMPDIR=$scratch "$BASH" -c 'source "$1/e2e-lib.sh"; e2e_keep=$2; kubectl get secret shop 2>"$2/own.err" || true' _ "$here" "$logged" 2>/dev/null
expect "a bare call whose caller sent stderr to its own file writes there" grep -q 'Error from server: password=SETDRIFT_REDACTED' "$logged/own.err"
expect "redacted" not grep -q sd-fake-secret-9b2e "$logged/own.err"
# E2E_RETRY_STDERR gives a caller that reads the error the last try's words, on the stderr it sent to a variable
retry_words() {
  PATH="$scratch/leakbin:$PATH" TMPDIR=$scratch "$BASH" -c 'say() { :; }; source "$1/e2e-lib.sh"; e2e_keep=$2; out=$(E2E_RETRY_STDERR=1 retry kube 5 -- kubectl get secret shop 2>&1); [[ $out == *"Error from server: password=SETDRIFT_REDACTED"* && $out != *sd-fake-secret* ]]' _ "$here" "$logged"
}
expect "E2E_RETRY_STDERR=1 gives the caller the last try's stderr, redacted" retry_words

# no file of a run keeps a credential, an AWS access key or a cloud account a CLI said, however the call was made, and the error stays readable
# the fake aws says them on stderr, and a step writes them from stdout into a raw and a diagnostic file, which the run's end redacts
# the key is built in two parts, so secret scanners dont flag this file
fake_key="AKIA""QZ7XW2LM4N5P6R8T"
mkdir -p "$scratch/keybin" "$scratch/keyrun" "$scratch/keyscript"
cat >"$scratch/keybin/aws" <<SH
#!/usr/bin/env bash
echo "An error occurred (AccessDenied) when calling the ListClusters operation: client_secret=sd-fake-secret-7d3a" >&2
echo "access key $fake_key of arn:aws:iam::123456789012:role/shop" >&2
echo '{"clusters": []}'
exit 254
SH
chmod +x "$scratch/keybin/aws"
cat >"$scratch/keyscript/keys.sh" <<'SCRIPT'
set -euo pipefail
source "$1/e2e-lib.sh"
source "$1/groundtruth/lib/kube.sh"
e2e_keep_dir keys
gt_work=$e2e_keep
cleanup() { local rc=$?; rc=$(e2e_rc "$rc"); e2e_raw_tidy "$rc"; exit "$rc"; }
trap cleanup EXIT
aws eks list-clusters >/dev/null 2>>"$(e2e_raw_log)" || true
out=$(aws eks list-clusters 2>&1) || true
printf '%s\n' "$out" >"$(e2e_raw captured)"
retry aws 5 -- aws eks list-clusters >/dev/null || true
gt_cli aws eks list-clusters >/dev/null || true
e2e_quiet listing aws eks list-clusters || true
aws eks list-clusters >/dev/null 2>/dev/null || true
aws eks list-clusters >/dev/null || true
mkdir -p "$e2e_keep/diag/keys"
printf 'password: sd-fake-secret-7d3a\nkey %s\n' "$2" >"$e2e_keep/diag/keys/stdout.txt"
printf 'token=sd-fake-secret-7d3a %s\n' "$2" >"$(e2e_raw stdout)"
aws eks list-clusters >/dev/null
echo "not reached"
SCRIPT
rc=0
PATH="$scratch/keybin:$PATH" E2E_KEEP_DIR=$scratch/keyrun/keep TMPDIR=$scratch/keyrun "$BASH" "$scratch/keyscript/keys.sh" "$here" "$fake_key" >"$scratch/keyrun.log" 2>&1 || rc=$?
expect "a bare call that fails stops the run with its exit code" test "$rc" = 254
expect "the run's log keeps no credential, key or account" not grep -qE "sd-fake-secret|$fake_key|123456789012" "$scratch/keyrun.log"
expect "no file of the run keeps them either" not grep -rqE "sd-fake-secret|$fake_key|123456789012" "$scratch/keyrun"
expect "the error stays readable in the raw files" grep -rq 'An error occurred (AccessDenied) when calling the ListClusters operation: client_secret=SETDRIFT_REDACTED' "$scratch/keyrun/keep"
expect "the key and the account are taken out" grep -rq 'arn:aws:iam::<account>:role/shop' "$scratch/keyrun/keep"
expect "a file written from stdout is redacted at the run's end" grep -q 'password: SETDRIFT_REDACTED' "$scratch/keyrun/keep"/keys-*/diag/keys/stdout.txt
expect "the call dropped to /dev/null isnt logged" test "$(grep -c '^--- aws at' "$scratch/keyrun/keep"/keys-*/raw/stderr.log)" = 2
last=$(grep -n '^aws eks list-clusters >/dev/null$' "$scratch/keyscript/keys.sh" | cut -d: -f1)
first=$(grep -n '^aws eks list-clusters >/dev/null 2>>' "$scratch/keyscript/keys.sh" | cut -d: -f1)
expect "the failed bare call is named on exit, by name and line" grep -qE "the last CLI call that failed: aws at keys.sh:$last, exit 254, what it said is in $scratch/keyrun/keep/keys-[^/]+/raw/stderr.log under --- aws at keys.sh:$last\$" "$scratch/keyrun.log"
expect "with the bare calls that failed before it" grep -q "the calls that failed before it, the latest last: aws at keys.sh:[0-9]*, exit 254" "$scratch/keyrun.log"
expect "but not a call whose caller kept its stderr" not grep -q "keys.sh:$first," "$scratch/keyrun.log"
expect "and without its arguments" not grep -q list-clusters "$scratch/keyrun.log"
expect "the run stops there" not grep -q 'not reached' "$scratch/keyrun.log"
expect "every raw file is readable by the user alone" test -z "$(find "$scratch/keyrun/keep" -type f ! -perm 600 ! -name '*.sh')"
# without a redactor a CLI's words are dropped, never kept as they are
nored=$(E2E_REDACTOR=/nonexistent PATH="$scratch/keybin:/usr/bin:/bin" TMPDIR=$scratch/keyrun "$BASH" -c 'source "$1/e2e-lib.sh"; e2e_keep=$2; aws eks list-clusters >/dev/null || true; cat "$2/raw/stderr.log"' _ "$here" "$scratch/keyrun/nored" 2>&1)
expect "with no redactor a CLI's words are dropped and the run says so" grep -q 'the redactor couldnt be built' <<<"$nored"
expect "never kept" not grep -qE "sd-fake-secret|$fake_key|AccessDenied" <<<"$nored"
# an E2E_REDACTOR a run inherits, a stale build or another program, is never trusted, the build of this checkout's sources is used
printf '#!/bin/sh\ncat\n' >"$scratch/keyrun/fake-redact" && chmod +x "$scratch/keyrun/fake-redact"
faked=$(E2E_REDACTOR=$scratch/keyrun/fake-redact PATH="$scratch/keybin:$PATH" TMPDIR=$scratch/keyrun "$BASH" -c 'source "$1/e2e-lib.sh"; e2e_keep=$2; echo "using $E2E_REDACTOR"; aws eks list-clusters >/dev/null || true; cat "$2/raw/stderr.log"' _ "$here" "$scratch/keyrun/faked" 2>&1)
expect "an inherited E2E_REDACTOR isnt used, the run says so" grep -q "E2E_REDACTOR isnt the build of this checkout's sources" <<<"$faked"
expect "the checkout's own build is used in its place" grep -qE "using $scratch/keyrun/setdrift-e2e-redactor-[0-9]+/redact-[0-9a-f]{64}$" <<<"$faked"
expect "so the words are redacted" grep -q 'client_secret=SETDRIFT_REDACTED' <<<"$faked"
expect "and nothing leaks" not grep -qE "sd-fake-secret|$fake_key" <<<"$faked"

# TODO: switch to #550's shell-parser scanner once it lands, in place of the regex below
# no script calls a CLI past its wrapper, with command, env, exec, xargs or timeout before it or by its path, only e2e-lib.sh's wrappers do
# bypasses takes folders and prints each such line in their scripts
bypasses() {
  grep -rnE '(^|[;&|({]|\$\(|\s)(command|env|exec|xargs|nohup|timeout|gtimeout|builtin|sudo)\s+(-[^ ]+\s+|[A-Za-z_][A-Za-z0-9_]*=[^ ]*\s+)*(kubectl|helm|az|aws|gcloud|gsutil|eksctl|kind)(\s|$|;)|(^|[;&|({]|\$\(|&&\s|\|\|\s)\s*"?[^ #"]*/(kubectl|helm|az|aws|gcloud|gsutil|eksctl|kind)"?(\s|$)' "$@" --include='*.sh' |
    grep -v "^$here/e2e-lib.sh:" | grep -vE '^[^:]+:[0-9]+:\s*#' || true
}
mkdir -p "$scratch/bypass"
# the planted calls are printed from parts, so the check doesnt find this line
printf 'split_upgrade() {\n  %s aws --region us-east-2 eks wait cluster-active\n  %s/kubectl get pods\n  %s KUBECONFIG=x kubectl get pods\n}\n' command /usr/local/bin env >"$scratch/bypass/steps.sh"
expect "the bypass check finds command, a path and env" test "$(bypasses "$scratch/bypass" | wc -l | tr -d ' ')" = 3
expect "no e2e or article script calls a CLI past its wrapper" test -z "$(bypasses "$here" "$here/../article2")"

# e2e_raw_tidy removes the raw folders of a run that passed, keeps those of a failed one at 0700 and says where, and prunes old ones
# tidy_run takes a status and runs a script that writes a raw file before any e2e_keep, then tidies with that status, printing its TMPDIR folder
tidy_run() {
  mkdir -p "$scratch/tidy"
  TMPDIR=$scratch/tidy "$BASH" -c 'say() { printf "%s\n" "$*" >&2; }; source "$1/e2e-lib.sh"; f=$(e2e_raw probe) && echo x >"$f"; dirname "$(dirname "$f")"; e2e_raw_tidy "$2"' _ "$here" "$1" 2>"$scratch/tidy.err"
}
d=$(tidy_run 0)
expect "a run that passed removes its raw folder in TMPDIR" test -n "$d" -a ! -e "$d"
d=$(tidy_run 1)
expect "a failed run keeps it" test -d "$d/raw"
expect "readable by the user alone" test "$(stat -c %a "$d" 2>/dev/null || stat -f %Lp "$d")" = 700
expect "and says where it is" grep -q "kept in $d," "$scratch/tidy.err"
# keep_run takes a status and whether the run made its folder, writes a raw file in it and tidies, printing the folder
keep_run() {
  E2E_KEEP_DIR=$scratch/keeproot TMPDIR=$scratch/tidy "$BASH" -c 'say() { :; }; source "$1/e2e-lib.sh"
    if [[ $3 == own ]]; then e2e_keep_dir shop; else e2e_keep=$4; mkdir -p "$e2e_keep"; fi
    f=$(e2e_raw probe) && echo x >"$f"; echo "$e2e_keep"; e2e_raw_tidy "$2"' _ "$here" "$1" "$2" "$scratch/keeproot/parent"
}
d=$(keep_run 0 own)
expect "a run that passed removes the raw folder of its own keep folder" test -d "$d" -a ! -e "$d/raw"
d=$(keep_run 1 own)
expect "a failed run keeps it" test -d "$d/raw"
d=$(keep_run 0 child)
expect "a step that writes into a folder another run made leaves its raw folder to that run" test -d "$d/raw"
mkdir -p "$scratch/keeproot/old-run/raw"
touch -t 202001010000 "$scratch/keeproot/old-run/raw"
keep_run 0 own >/dev/null
expect "a raw folder older than E2E_RAW_DAYS goes" test ! -e "$scratch/keeproot/old-run/raw"
expect "a newer one stays" test -d "$scratch/keeproot/parent/raw"

# e2e_redact_ids takes the account out of an Azure id and an ARN, and keeps the name at the end
expect "an Azure id loses its subscription" test "$(e2e_redact_ids <<<'/subscriptions/0000-1111/resourceGroups/shop/providers/Microsoft.Network/publicIPAddresses/shop-ip')" = '/subscriptions/<subscription>/resourceGroups/shop/providers/Microsoft.Network/publicIPAddresses/shop-ip'
expect "an ARN loses its account" test "$(e2e_redact_ids <<<'arn:aws:ec2:us-east-2:123456789012:volume/vol-0abc')" = 'arn:aws:ec2:us-east-2:<account>:volume/vol-0abc'

# a pinned input whose download meets a GitHub 503 is fetched again until it lands, and a 404 fails at once with nothing left behind
# curl here is a stand-in that fails its first $FAILS tries with $ERR, then writes the file named after -o
curl() {
  local try out=""
  try=$(( $(cat "$scratch/tries" 2>/dev/null || echo 0) + 1 ))
  echo "$try" >"$scratch/tries"
  while (($#)); do [[ $1 == -o ]] && out=$2; shift; done
  if ((try <= FAILS)); then : >"$out"; echo "$ERR" >&2; return 22; fi
  echo 'kind: List' >"$out"
}
# quietly takes a command and runs it with its stderr dropped, so the retry lines dont fill the test's output
quietly() { "$@" 2>/dev/null; }
e2e_inputs=$scratch/inputs
mkdir -p "$e2e_inputs"
ERR='curl: (22) The requested URL returned error: 503' FAILS=2
expect "fetch retries a 503" quietly e2e_fetch_url https://example.invalid/install.yaml one.yaml
expect "fetch tried three times" test "$(tries)" = 3
expect "and the file landed whole" test "$(cat "$e2e_inputs/one.yaml")" = "kind: List"
ERR='curl: (7) Failed to connect to raw.githubusercontent.com port 443' FAILS=1
expect "fetch retries a refused connection" quietly e2e_fetch_url https://example.invalid/install.yaml two.yaml
tries >/dev/null
ERR='curl: (22) The requested URL returned error: 404' FAILS=5
e2e_fetch_url https://example.invalid/install.yaml three.yaml >/dev/null 2>&1 && say "FAILED: a 404 passed" && fails=$((fails + 1))
expect "fetch tried a 404 once" test "$(tries)" = 1
expect "and left no file or part behind" test ! -e "$e2e_inputs/three.yaml" -a ! -e "$e2e_inputs/three.yaml.part"
unset -f curl

# the minimum uptime waits after ready, but never after ctrl-c or a cluster that never showed ready
E2E_MIN_UPTIME=3
e2e_ready_at=$(date +%s) e2e_signal=""
t0=$(date +%s); e2e_min_uptime 2>/dev/null
expect "the minimum uptime waited" test $(( $(date +%s) - t0 )) -ge 2
e2e_ready_at=$(date +%s) e2e_signal=INT
t0=$(date +%s); e2e_min_uptime 2>/dev/null
expect "ctrl-c skips the minimum uptime" test $(( $(date +%s) - t0 )) -le 1
e2e_ready_at="" e2e_signal=""
t0=$(date +%s); e2e_min_uptime 2>/dev/null
expect "a cluster never ready skips the minimum uptime" test $(( $(date +%s) - t0 )) -le 1
unset E2E_MIN_UPTIME

# the traps, ctrl-c records the signal and runs the cleanup once, a phase that fails under set -e stops the run and names itself
cat >"$scratch/run.sh" <<SCRIPT
set -euo pipefail
source "$here/e2e-lib.sh"
cleanup() { local rc=\$?; e2e_cleanup_begins 2>/dev/null; false; echo "cleanup rc=\$rc signal=\${e2e_signal:-none} phase=\${e2e_phase:-none}"; exit "\$rc"; }
e2e_traps cleanup
step() { false; echo "after false"; }
case \$1 in
  fail) phase populate step ;;
  int) sleep 30 & wait ;;
esac
SCRIPT
out=$(bash "$scratch/run.sh" fail 2>/dev/null) || true
expect "a failing phase stops at its first error and names itself, and a failed cleanup step doesnt stop the cleanup" test "$out" = "cleanup rc=1 signal=none phase=populate"
bash "$scratch/run.sh" int >"$scratch/int.out" 2>/dev/null &
sleep 1
# a background job ignores SIGINT, so the test sends TERM, which takes the same path as ctrl-c
kill -TERM $! 2>/dev/null || true
wait $! 2>/dev/null || true
expect "a signal is recorded and the cleanup runs once" test "$(cat "$scratch/int.out")" = "cleanup rc=143 signal=TERM phase=none"

# phase keeps the caller's names, a command run as a phase sees the script's name, nodes and started, never the library's locals
name=setdrift-e2e-aks-1 nodes=2 started=7
seen() { echo "$name $nodes $started"; }
expect "phase hides none of the caller's names" test "$(phase identity seen 2>/dev/null)" = "setdrift-e2e-aks-1 2 7"
# no local of the library takes a name the scripts use as a global
expect "the library declares no local the scripts use as a global" \
  not grep -nE 'local [^#]*\b(name|context|config|nodes|started|run|work|zone|project|cloud|rg|version|size|location)\b' "$here/e2e-lib.sh"

# mask hides subscription ids, account ids and addresses
expect "mask hides ids and addresses" test "$(echo 'sub 00000000-1111-2222-3333-444444444444 acct 123456789012 ip 10.1.2.3' | mask)" = 'sub <id> acct <account> ip <ip>'

# e2e_lock lets one of two racing takers win, on a free lock and on the lock of an ended run, and the loser stops
locks=$scratch/cache/setdrift-e2e/locks
cat >"$scratch/taker.sh" <<SCRIPT
say() { printf '%s\n' "\$*" >&2; }
source "$here/e2e-lib.sh"
e2e_lock race || exit 1
echo won >"$scratch/won.\$\$"
sleep 2
SCRIPT
# race takes how the lock starts, free or ended, runs two takers at once and prints how many won
race() {
  rm -rf "$locks" "$scratch"/won.*
  mkdir -p "$locks"
  if [[ $1 == ended ]]; then
    mkdir "$locks/race"
    bash -c 'echo $$' >"$locks/race/pid"
  fi
  XDG_CACHE_HOME=$scratch/cache bash "$scratch/taker.sh" 2>/dev/null &
  local a=$!
  XDG_CACHE_HOME=$scratch/cache bash "$scratch/taker.sh" 2>/dev/null &
  local b=$!
  wait "$a" || true
  wait "$b" || true
  find "$scratch" -maxdepth 1 -name 'won.*' | wc -l | tr -d ' '
}
lock_ok=1
for _ in 1 2 3 4 5; do
  [[ $(race free) == 1 ]] || lock_ok=0
  [[ $(race ended) == 1 ]] || lock_ok=0
done
expect "one of two racing takers wins a free lock and an ended runs lock" test "$lock_ok" = 1
expect "a takeover leaves no takeover or stale folder" test -z "$(find "$locks" -maxdepth 1 -name 'race.*')"
# a holder that is alive keeps its lock, and e2e_unlock leaves a lock another run took
rm -rf "$locks"
mkdir -p "$locks/race"
echo $$ >"$locks/race/pid"
expect "a live holder keeps its lock" not env XDG_CACHE_HOME="$scratch/cache" bash "$scratch/taker.sh"
expect "e2e_unlock leaves a lock this run doesnt hold" bash -c "say() { :; }; source '$here/e2e-lib.sh'; e2e_lock_dir='$locks/race'; echo 1 >'$locks/race/pid'; e2e_unlock; test -d '$locks/race'"
# a lock folder with no pid yet is held for e2e_lock_grace, 60 seconds, the grace lock_held in testclusters.sh gives it too, then taken over
# ago takes seconds and prints that time ago for touch -t, BSD date then GNU date
ago() { date -d "-$1 sec" +%Y%m%d%H%M.%S 2>/dev/null || date -v-"$1"S +%Y%m%d%H%M.%S; }
rm -rf "$locks"
mkdir -p "$locks/race"
touch -t "$(ago 30)" "$locks/race"
expect "a lock folder 30 seconds old with no pid yet is held" not env XDG_CACHE_HOME="$scratch/cache" bash "$scratch/taker.sh"
expect "the grace of a lock folder with no pid is 60 seconds" test "${e2e_lock_grace:-}" = 60
touch -t "$(ago 90)" "$locks/race"
expect "a lock folder 90 seconds old with no pid is taken over" env XDG_CACHE_HOME="$scratch/cache" bash "$scratch/taker.sh"
# a takeover writes the new lock's pid before it removes its .takeover folder, so a reader always finds one of them with a pid
rm -rf "$locks" "$scratch/order"
mkdir -p "$locks/race"
bash -c 'echo $$' >"$locks/race/pid"
expect "a takeover writes the pid before it removes .takeover" bash -c "
  say() { :; }
  source '$here/e2e-lib.sh'
  rm() { if [[ \${!#} == *.takeover ]]; then if [[ -s \${!#%.takeover}/pid ]]; then echo pid-first >>'$scratch/order'; else echo pid-late >>'$scratch/order'; fi; fi; command rm \"\$@\"; }
  XDG_CACHE_HOME='$scratch/cache' e2e_lock race && [[ \$(cat '$scratch/order') == pid-first ]]"
rm -rf "$locks"

# e2e_mkdir_once lets exactly one of many racers make a folder, which the mkdir of uutils coreutils doesnt, and fails on one already there
mk_ok=1
for _ in 1 2 3 4 5; do
  rm -rf "$scratch/once" "$scratch"/made.*
  for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16; do
    (e2e_mkdir_once "$scratch/once" && : >"$scratch/made.$i") &
  done
  wait
  [[ $(find "$scratch" -maxdepth 1 -name 'made.*' | wc -l | tr -d ' ') == 1 ]] || mk_ok=0
done
expect "one of 16 racers makes a folder with e2e_mkdir_once" test "$mk_ok" = 1
expect "e2e_mkdir_once fails on a folder already there" not e2e_mkdir_once "$scratch/once"
# every test and set of a lock in the library goes through e2e_mkdir_once, never a bare mkdir
expect "the library takes no lock with a bare mkdir" not grep -nE '(^|[^_])mkdir "\$(dir|1)' "$here/e2e-lib.sh"

# the class of an EKS cluster's NLB is the one it serves, a standard cluster with the AWS Load Balancer Controller its, Auto Mode's otherwise
# kubectl stands in for the cluster's CRDs and CSIDrivers, named in FAKE_CRDS, failing when FAKE_CRDS is fail, or on the one in FAKE_CRD_FAIL alone
kubectl() {
  [[ ${FAKE_CRDS:-} == fail ]] && return 1
  [[ -n ${FAKE_CRD_FAIL:-} && " $* " == *" get "*" $FAKE_CRD_FAIL "* ]] && return 1
  local crd
  for crd in ${FAKE_CRDS:-}; do [[ " $* " == *" get crd $crd "* || " $* " == *" get csidriver $crd "* ]] && echo "x/$crd"; done
  return 0
}
expect "a cluster with the AWS Load Balancer Controller and no Auto Mode gets its class" \
  test "$(FAKE_CRDS=targetgroupbindings.elbv2.k8s.aws e2e_eks_nlb_class shop)" = service.k8s.aws/nlb
expect "an Auto Mode cluster gets Auto Mode's class" test "$(FAKE_CRDS=nodeclasses.eks.amazonaws.com e2e_eks_nlb_class shop)" = eks.amazonaws.com/nlb
expect "an Auto Mode cluster that also runs the controller keeps Auto Mode's class" \
  test "$(FAKE_CRDS="nodeclasses.eks.amazonaws.com targetgroupbindings.elbv2.k8s.aws" e2e_eks_nlb_class shop)" = eks.amazonaws.com/nlb
nlb_fails() { ! FAKE_CRDS=fail e2e_eks_nlb_class shop >/dev/null; }
expect "a cluster whose CRDs cant be read fails the pick" nlb_fails
nlb_auto_unread() { ! FAKE_CRDS=targetgroupbindings.elbv2.k8s.aws FAKE_CRD_FAIL=nodeclasses.eks.amazonaws.com e2e_eks_nlb_class shop >/dev/null; }
expect "a cluster whose Auto Mode CRD cant be read fails the pick, never takes it for a standard one" nlb_auto_unread
# the EBS provisioner is the one whose CSIDriver the cluster has, never a guess
expect "a cluster with the EBS CSI driver's CSIDriver gets its provisioner" test "$(FAKE_CRDS=ebs.csi.aws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.aws.com
expect "a cluster with Auto Mode's CSIDriver gets Auto Mode's provisioner" test "$(FAKE_CRDS=ebs.csi.eks.amazonaws.com e2e_eks_ebs_provisioner shop)" = ebs.csi.eks.amazonaws.com
ebs_none() { ! FAKE_CRDS=nodeclasses.eks.amazonaws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster with neither CSIDriver fails the pick, even with Auto Mode's NodeClass CRD, it never falls back" ebs_none
ebs_both() { ! FAKE_CRDS="ebs.csi.aws.com ebs.csi.eks.amazonaws.com" e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster with both CSIDrivers fails the pick" ebs_both
ebs_csi_unread() { ! FAKE_CRDS=ebs.csi.eks.amazonaws.com FAKE_CRD_FAIL=ebs.csi.aws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster whose EBS CSI driver's CSIDriver cant be read fails the pick" ebs_csi_unread
ebs_auto_unread() { ! FAKE_CRDS=ebs.csi.aws.com FAKE_CRD_FAIL=ebs.csi.eks.amazonaws.com e2e_eks_ebs_provisioner shop >/dev/null 2>&1; }
expect "a cluster whose Auto Mode CSIDriver cant be read fails the pick" ebs_auto_unread
unset -f kubectl

# kubectl stands in for the claims of a namespace, each in FAKE_PVCS as name=phase, failing on the one in FAKE_PVC_FAIL
kubectl() {
  local c
  [[ -n ${FAKE_PVC_FAIL:-} && " $* " == *" get pvc $FAKE_PVC_FAIL "* ]] && return 1
  for c in ${FAKE_PVCS:-}; do [[ " $* " == *" get pvc ${c%%=*} "* ]] && printf '%s' "${c#*=}"; done
  return 0
}
claims_bound() { FAKE_PVCS="scratch=Bound data-db-0=Bound" e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "claims all Bound are bound" claims_bound
claims_pending() { ! FAKE_PVCS="scratch=Bound data-db-0=Pending" e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "a Pending claim isnt bound" claims_pending
claims_missing() { ! FAKE_PVCS="scratch=Bound" e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "a missing claim isnt bound" claims_missing
claims_unread() { ! FAKE_PVCS="scratch=Bound data-db-0=Bound" FAKE_PVC_FAIL=data-db-0 e2e_claims_bound shop sd-apps scratch data-db-0; }
expect "a claim that cant be read isnt bound" claims_unread
unset -f kubectl

# a cloud call that hangs, a program on PATH like aws, which also starts a child that hangs, as a CLI's helper would
mkdir -p "$scratch/bin"
printf '#!/usr/bin/env bash\nsleep 300 &\nsleep 300\n' >"$scratch/bin/hungcloud"
printf '#!/usr/bin/env bash\necho answered\n' >"$scratch/bin/quickcloud"
# stubborncloud ignores TERM, so only a KILL stops it
printf '#!/usr/bin/env bash\ntrap "" TERM\nsleep 300 &\nwait\n' >"$scratch/bin/stubborncloud"
chmod +x "$scratch/bin/hungcloud" "$scratch/bin/quickcloud" "$scratch/bin/stubborncloud"
# cut takes a command and succeeds when it fails within 10 seconds, the deadline being 2
cut_within() {
  local start rc=0
  start=$(date +%s)
  PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 "$@" >/dev/null 2>&1 || rc=$?
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung cloud call is cut by its deadline and fails" cut_within e2e_deadline hungcloud list
expect "a quick cloud call passes through its deadline with its answer" test "$(PATH="$scratch/bin:$PATH" e2e_deadline quickcloud)" = answered
deadline_status() { local rc=0; e2e_deadline false || rc=$?; ((rc == 1)); }
expect "a cloud call's own failure keeps its status" deadline_status
no_timeout() { ! PATH=/nonexistent "$BASH" -c 'source "$1"; e2e_deadline true' _ "$here/e2e-lib.sh" 2>/dev/null; }
expect "without timeout or gtimeout a cloud call fails, never runs without a deadline" no_timeout
# fx_aws, the fixture sweep's aws, runs under the deadline
fx_aws_cut() {
  local rc=0 start
  start=$(date +%s)
  (
    source "$here/fixture-cloud.sh"
    fx_region=us-east-2 fx_profile=""
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/aws"
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 fx_aws ec2 describe-volumes >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/aws"
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung aws call of the fixture sweep is cut by its deadline" fx_aws_cut
# the fixture sweep's gcloud and az lists run under the deadline too
fx_list_cut() {
  local cli=$1 rc=0 start
  shift
  start=$(date +%s)
  (
    source "$here/fixture-lib.sh"
    source "$here/fixture-cloud.sh"
    : >"$scratch/rec"
    fx_project=shop fx_gcp_kinds=forwarding-rules account=shop fixture_node_rg=MC_shop
    ln -sf "$scratch/bin/hungcloud" "$scratch/bin/$cli"
    PATH="$scratch/bin:$PATH" E2E_CLI_DEADLINE=2 "$@" >/dev/null 2>&1
  ) || rc=$?
  rm -f "$scratch/bin/$cli"
  ((rc != 0 && $(date +%s) - start < 10))
}
expect "a hung gcloud list of the fixture sweep is cut by its deadline" fx_list_cut gcloud fx_gcp_found "$scratch/rec"
expect "a hung az resource list of the fixture inventory is cut by its deadline" fx_list_cut az fx_azure_inventory

# the watchdog, past its limit, stops a run hung on a cloud call, and its cleanup still sweeps, then downs
cat >"$scratch/run.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
source "$1"
say() { printf '%s\n' "$*" >&2; }
log=$2
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins
  echo swept >>"$log"
  echo down >>"$log"
  exit "$rc"
}
e2e_traps cleanup
e2e_watchdog "${3:-2}"
# a hung call whose failure the run goes past, so only the watchdog's signal to the run itself ends it
out=$(stubborncloud) || true
echo "not cut: $out" >>"$log"
e2e_done=1
SH
watchdog_cuts() {
  local start rc=0
  start=$(date +%s)
  PATH="$scratch/bin:$PATH" E2E_KILL_GRACE=2 bash "$scratch/run.sh" "$here/e2e-lib.sh" "$scratch/wd.log" 2 2>/dev/null || rc=$?
  ((rc != 0 && $(date +%s) - start < 20)) && test "$(cat "$scratch/wd.log")" = "$(printf 'swept\ndown')"
}
expect "past its limit the watchdog stops a hung run, which fails, and its cleanup sweeps then downs" watchdog_cuts
cat >"$scratch/ok.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
source "$1"
say() { printf '%s\n' "$*" >&2; }
log=$2
cleanup() { local rc=$?; rc=$(e2e_rc "$rc"); e2e_cleanup_begins; echo "cleaned $rc" >>"$log"; sleep 4 && echo "after $rc" >>"$log"; exit "$rc"; }
e2e_traps cleanup
e2e_watchdog 2
e2e_done=1
SH
watchdog_spares_cleanup() {
  local rc=0
  # a cleanup's processes ignore TERM, as e2e_cleanup_begins does, so a watchdog left going would KILL its sleep past a grace of 1
  E2E_KILL_GRACE=1 bash "$scratch/ok.sh" "$here/e2e-lib.sh" "$scratch/ok.log" 2>/dev/null || rc=$?
  ((rc == 0)) && test "$(cat "$scratch/ok.log")" = "$(printf 'cleaned 0\nafter 0')"
}
expect "a run that ends in time passes, and the watchdog never cuts its cleanup" watchdog_spares_cleanup
unset -f kubectl

if ((fails > 0)); then
  say "$fails failed"
  exit 1
fi
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
