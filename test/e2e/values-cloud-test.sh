#!/usr/bin/env bash
# tests values-cloud.sh without a cluster or a cloud, with a fake kubectl on PATH and the real go tests behind it
#
#   values-cloud-test.sh   prints ok or FAILED for each case, and exits 1 when any failed
set -euo pipefail
# the test runs again under timeout, so a hang fails it after 600 seconds rather than holding the job, TEST_DEADLINE marks the run under it
if [ -z "${TEST_DEADLINE:-}" ] && command -v timeout >/dev/null; then
  TEST_DEADLINE=600 exec timeout -k 10 600 bash "$0" "$@"
fi

here=$(cd "$(dirname "$0")" && pwd)
say() { printf '==> %s\n' "$*" >&2; }
# shellcheck source=e2e-lib.sh
source "$here/e2e-lib.sh"
# shellcheck source=fixture-lib.sh
source "$here/fixture-lib.sh"
# shellcheck source=values-cloud.sh
source "$here/values-cloud.sh"
export E2E_RETRY_FIRST_PAUSE=0 E2E_VALUES_POLL=0 E2E_VALUES_SECONDS=0
tmp=$(mktemp -d)
# cleanup deletes the scratch folder however the test ends
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT
mkdir -p "$tmp/bin"
fails=0
failed=0
# check counts the run's failed checks, as cloud-run.sh's does
check() {
  local what=$1
  shift
  "$@" >/dev/null 2>&1 || { say "check failed: $what"; failed=$((failed + 1)); }
}

# expect takes a description and a command, and counts a failure when the command fails
expect() {
  local what=$1
  shift
  if "$@"; then say "ok: $what"; else say "FAILED: $what"; fails=$((fails + 1)); fi
}

real_kubectl=$(command -v kubectl)
export real_kubectl FAKE_DIR=$tmp
# the fake cluster takes every apply, and answers each claim and Service as FAKE_ANSWER says: refused, bound, public, internal or silent
cat >"$tmp/bin/kubectl" <<'SH'
#!/usr/bin/env bash
args=" $* "
case $args in
  *" label --local "* | *" create namespace "*)
    # the real kubectl renders these without a cluster, so the fake context is left out
    a=()
    while (($#)); do
      case $1 in --context) shift ;; --context=*) ;; *) a+=("$1") ;; esac
      shift
    done
    exec "$real_kubectl" "${a[@]}" ;;
  *" get -f "*) ;;
  *" apply "*)
    echo "$args" >>"$FAKE_DIR/applies"
    [[ $args != *" -f - "* ]] || cat >/dev/null ;;
  *" get csidriver ebs.csi.aws.com "*) echo csidriver/ebs.csi.aws.com ;;
  *" get csidriver "*) ;;
  *" get events "*)
    if [[ $FAKE_ANSWER == refused ]]; then echo '{"items": [{"reason": "ProvisioningFailed", "message": "InvalidParameterValue"}]}'; else echo '{"items": []}'; fi ;;
  *" get pvc "*) if [[ $FAKE_ANSWER == bound ]]; then echo '{"status": {"phase": "Bound"}}'; else echo '{"status": {"phase": "Pending"}}'; fi ;;
  *" get service "*)
    case $FAKE_ANSWER in
      public) echo '{"status": {"loadBalancer": {"ingress": [{"ip": "203.0.113.7"}]}}}' ;;
      internal) echo '{"status": {"loadBalancer": {"ingress": [{"ip": "10.0.0.7"}]}}}' ;;
      *) echo '{"status": {}}' ;;
    esac ;;
  *) echo "unexpected kubectl $*" >&2; exit 9 ;;
esac
SH
chmod +x "$tmp/bin/kubectl"
export PATH=$tmp/bin:$PATH
e2e_ctx=fake
e2e_root=$(cd "$here/../.." && pwd)
export E2E_FIXTURE_RUN=0101abcd

# run takes a cloud and an answer, and runs values_cloud against it, failed counting its failed checks
run() {
  cloud=$1
  export FAKE_ANSWER=$2
  failed=0
  e2e_keep=$tmp/$1-$2 work=$tmp/$1-$2
  mkdir -p "$work"
  values_cloud >"$work/out" 2>&1
}
# outcomes takes nothing and prints what the cloud did, each once
outcomes() { cut -f4 "$e2e_keep/values-cloud.tsv" | sort -u | tr '\n' ' '; }

run aws refused
expect "on AWS a cloud that refuses everything is recorded as refusing" test "$(outcomes)" = "refused "
expect "a value the case says is misread but the cloud refused fails the run" test "$failed" = 1
expect "every object applied is of the run" sh -c "! grep -v -e sd-e2e-0101abcd -e ' -f ' '$tmp/applies'"
run azure silent
expect "a cloud that never answers concludes nothing and fails nothing" test "$failed/$(outcomes)" = "0/undetermined "
run azure public
expect "a public address is recorded as public" grep -q "$(printf 'values/aks-lb-internal\t"*yes"*\tmisreads\tpublic')" "$e2e_keep/values-cloud.tsv"
run gcp bound
expect "a claim the cloud binds that the case says it refuses fails the run" test "$failed" = 1
for c in "refuses refused" "refuses undetermined" "misreads public" "misreads accepted" "record accepted" "record refused" "accepts accepted"; do
  expect "$c is no contradiction" values_verdict ${c% *} ${c#* }
done

((fails == 0)) || { say "$fails failed"; exit 1; }
say "all passed"
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
