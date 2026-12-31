#!/usr/bin/env bash
# retry, kc, the waits and the checked reads, with the fatal and transient errors of each class, a part of e2e-lib.sh, which sources every part in order, never source it on its own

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

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
