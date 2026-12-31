#!/usr/bin/env bash
# measures SetDrift's footprint on a cluster through an e2e run: what it runs, asks for and uses, its images, RBAC and other objects,
# where it sends data and that it makes no cloud resources, then checks it all against footprint-budget.yaml
#
#   footprint.sh begin --context <context> --namespaces <ns,ns> --keep <run folder> --cloud <eks|aks|gke|kind> [--cluster <name>] [--owner <pid>]
#                                                    first inventory, then sampling; with --owner, as a run script that isn't make passes its own pid,
#                                                    the sampler stops once that process ends, so a run killed before its cleanup leaves none polling
#   footprint.sh mark <label> --keep <run folder>    takes another inventory, like after-install
#   footprint.sh end --keep <run folder>             stops sampling, takes the last inventory, writes footprint.json and checks the budget
#   footprint.sh check --keep <run folder>           checks an existing footprint.json against the budget again
#   footprint.sh installs --cloud <eks|aks|gke|kind>  prints yes when the session means to install SetDrift, so it's measured, no when not,
#                                                    see e2e_installs_setdrift; the EKS make targets begin and end only on yes
#   footprint.sh secrets --context <context> --namespaces <ns,ns>   prints each Secret's namespace, name and type as the footprint reads them, from Tables alone;
#                                                    FOOTPRINT_TRACE=<file> adds the proxy's -v=9 log and curl's trace of each answer to that file;
#                                                    the trace holds every answer whole and the proxy's headers, so it must never be uploaded, kept as an
#                                                    artifact or committed: it's refused inside the e2e cache or a run folder, which failed runs upload,
#                                                    whatever the case of its path, and as a symlink or a file with another hard link, is made readable by this user alone,
#                                                    and is never passed to the sampler
#   footprint.sh leftovers --stage namespace --keep <run folder> --namespaces <ns,ns>   after helm uninstall, before anything else in them is deleted,
#                                                    finds every object still in those namespaces but the test's own
#   footprint.sh leftovers [--stage cluster] --keep <run folder> --namespaces <ns,ns>   once the namespaces are deleted too, finds them, and anything
#                                                    of SetDrift's tied to them, still anywhere on the cluster
#
# begin with --keep auto makes a run folder named <cloud>-footprint-<time> and remembers it by cluster with a session id, so a later mark or end needs only --cluster,
# as the EKS make targets do; a command that finds its folder that way fails unless the folder holds that session's settings and begin's data and the cluster's UID
# matches, and an end in a session that installs no SetDrift stops another session's sampler and forgets its pointer, without checking it
# end writes footprint.json and footprint-diff.json, the diff with the last footprint.json kept for the same cloud, kind of run and cluster, into the run folder,
# and adds a short table to report.md there; it exits 1 when an item is over its budget, a SetDrift container was OOMKilled or the budget file is wrong,
# and warns at 80%; a measurement that fails or a check that crashes exits non-zero too, with the reason, since a check passes only on what it measured,
# and the callers tear down whatever it returns
# end or check with no footprint begun passes, unless the session means to install SetDrift (--cloud and e2e_installs_setdrift), then it fails
#
# the namespaces are the release namespaces, setdrift and setdrift-agent in the e2e runs; cluster-scoped objects count when SetDrift's labels,
# a Helm release in one of those namespaces, a setdrift name or a binding to a SetDrift ServiceAccount mark them
# usage comes from the kubelet's cAdvisor, read-only through the API server's node proxy, every FOOTPRINT_CADVISOR_INTERVAL seconds (5) and once more
# just before the teardown: every container in the namespaces, init and Job containers too, at p50, p90, p95, p99 and max, memory as the working set (container_memory_working_set_bytes),
# and its percent of the container's limit, a warning over 80%; a run with SetDrift running and no reading, or a long-running container with none, fails;
# a read that failed after its retries, a node's or a namespace's pod list, gives no total at its time and is a warning with its times, and the run
# fails past the coverage bound at the top of footprint.py; a node the API says is gone, whose pods ended, is a warning; a container with no
# CPU or memory measure fails, and each time a total leaves out, as a container's first read before its CPU has a rate, is a warning naming the container;
# the metrics API's windowed average (metrics-server) every FOOTPRINT_INTERVAL seconds (30) is kept only as a fallback
# a Secret is only ever listed as a Table with includeObject=None, through kubectl proxy on a private socket and curl, so no value or annotation
# crosses the wire; every listing of names alone in the leftovers checks is read the same way
# end's inventory and the registry reads are best effort, one try per call, and stop at FOOTPRINT_END_SECONDS (120), so a sick cluster never holds up its teardown
# begin's sweep and each leftovers stage stop reading at FOOTPRINT_READ_SECONDS (300), the namespace stage after its FOOTPRINT_LEFTOVER_SECONDS too;
# each list not read by then is marked unreadable
# every read that fails, or comes back empty where no cluster is empty, is marked unreadable, and an unreadable kind fails the check:
# a check passes only on what it measured
# FOOTPRINT_BUDGET names another budget file, FOOTPRINT_MAX_HOURS stops a sampler nobody ended (6), FOOTPRINT_UNREACHABLE_SECONDS stops one whose cluster
# hasn't answered that long (600), FOOTPRINT_NO_REGISTRY=1 skips the image size reads
# it only reads the cluster, and reads registries only for manifests, never layers
set -euo pipefail

fp_here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fp_root=$(cd "$fp_here/../.." && pwd)
# sourcing e2e-lib.sh for say and retry
# shellcheck source=e2e-lib.sh
source "$fp_here/e2e-lib.sh"
# every kubectl call gets a deadline, E2E_KUBE_DEADLINE (600), past its own --request-timeout and fp_timeout, so no call outlives a run;
# the proxy, which lives for the command, runs the program itself, in the background
e2e_bound_clis 120
fp_cache=${E2E_KEEP_DIR:-$HOME/.cache/setdrift-e2e}
# the raw folder being filled, removed however the script ends, since it holds ConfigMap data and pod specs
fp_raw=""
# set when end or check fails on purpose, with its reason already said: a breach, a budget file it can't use or a measurement it couldn't make
fp_breach=""
# fp_cleanup removes it and keeps the script's status, a crash on an unset variable still exits non-zero
# begin, a mark or a leftovers check that stops with an error measured nothing, so it's recorded in failed.txt, which fails the check;
# an end or check that stops with an error checked nothing, so it fails too
fp_cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  [[ -z $fp_raw ]] || rm -rf "$fp_raw"
  fp_proxy_down
  if ((rc != 0)) && [[ -d ${fp_dir:-} ]]; then
    case ${cmd:-} in
      begin) echo "the begin inventory or the cluster's baseline, which stopped with an error (status $rc)" >>"$fp_dir/failed.txt" ;;
      mark) echo "the $label inventory, which stopped with an error (status $rc)" >>"$fp_dir/failed.txt" ;;
      leftovers) echo "the $fp_stage leftovers check of $fp_scope, which stopped with an error (status $rc)" >>"$fp_dir/failed.txt" ;;
    esac
  fi
  if [[ ${cmd:-} == end || ${cmd:-} == check ]] && ((rc != 0)) && [[ -z $fp_breach ]]; then
    say "footprint: FAILED: the measurement stopped with an error (status $rc), so the footprint wasn't checked"
  fi
  # the one way out of every end, and of a begin that fails, however it ends: a refusal, an early return, an error or a TERM or INT,
  # so no path can leave a sampler polling for hours; a sampler that ends, however it ends, takes its process group with it, see footprint.py supervise
  case ${cmd:-} in
    end) fp_stop_keep_sampler ;;
    begin) ((rc == 0)) || fp_stop_keep_sampler ;;
  esac
  exit "$rc"
}
# fp_stop_keep_sampler stops the sampler of the run folder the command was given or found by the pointer, with all of its process group,
# when one of this folder's still runs; it records the failure only in a folder this end owns, see fp_end_owns
fp_stop_keep_sampler() {
  local d=${fp_keep:-}/footprint pid
  [[ -n ${fp_keep:-} && $fp_keep != auto && -d $d ]] || return 0
  fp_dir=$d
  pid=$(cat "$d/sampler.pid" 2>/dev/null || true)
  [[ $pid =~ ^[0-9]+$ ]] && ((pid > 1)) || return 0
  fp_sampler_alive "$d" || fp_group_ours "$pid" || return 0
  if [[ -n ${fp_end_owns:-} ]]; then fp_stop_sampler || true; else fp_stop_sampler quiet || true; fi
}
e2e_traps fp_cleanup
# fp_exit takes a status and ends the script there on purpose
fp_exit() {
  e2e_done=1
  exit "$1"
}

fp_usage() {
  sed -n '2,26p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

# fp_read_deadline, when set, is the Unix time a stage's reads stop at; fp_left takes a number of seconds and prints the fewer of them and the
# seconds left before it, and fails once it has passed
fp_read_deadline=""
fp_left() {
  local left
  if [[ -z ${fp_read_deadline:-} ]]; then
    echo "$1"
    return 0
  fi
  left=$((fp_read_deadline - $(date +%s)))
  ((left > 0)) || return 1
  echo $((left < $1 ? left : $1))
}

# fp_k takes kubectl arguments and runs them against the run's context
# retried on transient API errors for up to a minute, or with FP_QUICK set, as end does, tried once with a 10 second timeout
# every try, and the retries together, stop at a deadline of their own, since --request-timeout doesn't bound a dial or a credential plugin,
# and at fp_read_deadline
fp_k() {
  local secs
  if [[ -n ${FP_QUICK:-} ]]; then
    secs=$(fp_left 15) || return 1
    fp_timeout "$secs" kubectl --context "$fp_context" --request-timeout=10s "$@"
  else
    secs=$(fp_left 180) || return 1
    fp_timeout "$secs" fp_retry_kube "$@"
  fi
}
fp_retry_kube() { E2E_RETRY_FIRST_PAUSE=${E2E_RETRY_FIRST_PAUSE:-5} retry kube 60 -- fp_timeout 70 kubectl --context "$fp_context" --request-timeout=60s "$@"; }

# fp_tree takes a pid and holds it and every process under it still, so none starts another, and prints them
# a STOP is delivered in its own time, on Linux often after kill returns, so its children are listed only once it shows stopped, T, or is gone,
# else a child it forks in between is missed
fp_tree() {
  local child st n=0
  kill -STOP "$1" 2>/dev/null || return 0
  echo "$1"
  while ((n < 50)); do
    st=$(ps -o stat= -p "$1" 2>/dev/null) || break
    [[ $st != T* && $st != Z* ]] || break
    sleep 0.02
    n=$((n + 1))
  done
  for child in $(pgrep -P "$1" 2>/dev/null); do fp_tree "$child"; done
}

# fp_any_alive takes pids and succeeds when one still runs, a zombie waiting to be reaped counts as gone
fp_any_alive() {
  local p st
  for p in "$@"; do
    st=$(ps -o stat= -p "$p" 2>/dev/null) || continue
    [[ $st == Z* ]] || return 0
  done
  return 1
}

# fp_kill_tree takes a pid and stops it and every process under it: TERM, then FP_KILL_GRACE seconds (3), then KILL for any that ignored it
fp_kill_tree() {
  local pids p left
  pids=$(fp_tree "$1")
  [[ -n $pids ]] || return 0
  # shellcheck disable=SC2086 # one pid per word
  for p in $pids; do kill -TERM "$p" 2>/dev/null || true; done
  for p in $pids; do kill -CONT "$p" 2>/dev/null || true; done
  left=$((${FP_KILL_GRACE:-3} * 10))
  # shellcheck disable=SC2086
  while ((left > 0)) && fp_any_alive $pids; do
    sleep 0.1
    left=$((left - 1))
  done
  for p in $pids; do kill -KILL "$p" 2>/dev/null || true; done
}

# fp_timeout takes seconds and a command, and runs it, stopping it and everything under it when it runs past them
fp_timeout() {
  local secs=$1 pid dog rc=0
  shift
  "$@" &
  pid=$!
  (
    sleep "$secs"
    fp_kill_tree "$pid"
  ) &
  dog=$!
  wait "$pid" || rc=$?
  fp_kill_tree "$dog"
  wait "$dog" 2>/dev/null || true
  return "$rc"
}

# the Accept header of a Table, the rows the API server prints for kubectl, asked for with includeObject=None so no row carries its object,
# not even its metadata: a Secret's annotations can hold its value, as kubectl apply's last-applied-configuration does
fp_table_accept='application/json;as=Table;v=v1;g=meta.k8s.io'
fp_sock=""
fp_proxy_pid=""

# fp_proxy_up starts kubectl proxy on a socket in a folder only this user reads, for the Table reads curl makes; it refuses every method but GET
# and gives the proxy 30 seconds to start, fewer when fp_read_deadline comes sooner
fp_proxy_up() {
  local left secs
  [[ -z $fp_proxy_pid ]] || return 0
  secs=$(fp_left 30) || return 1
  left=$((secs * 10))
  fp_sock=$(mktemp -d /tmp/fp-proxy.XXXXXX)/api.sock
  # the folder is named in the footprint folder too, so a collection stopped on its deadline, which can't clean up, leaves none
  [[ ! -d ${fp_dir:-} ]] || dirname "$fp_sock" >>"$fp_dir/proxy-dirs.txt"
  if [[ -n ${FOOTPRINT_TRACE:-} ]]; then
    command kubectl --context "$fp_context" proxy --unix-socket="$fp_sock" --reject-methods='^(POST|PUT|PATCH|DELETE|OPTIONS|CONNECT|TRACE)$' -v=9 \
      >>"$FOOTPRINT_TRACE" 2>&1 </dev/null &
  else
    command kubectl --context "$fp_context" proxy --unix-socket="$fp_sock" --reject-methods='^(POST|PUT|PATCH|DELETE|OPTIONS|CONNECT|TRACE)$' \
      >/dev/null 2>&1 </dev/null &
  fi
  fp_proxy_pid=$!
  until [[ -S $fp_sock ]]; do
    left=$((left - 1))
    ((left > 0)) && kill -0 "$fp_proxy_pid" 2>/dev/null || { fp_proxy_down; return 1; }
    sleep 0.1
  done
}

fp_proxy_down() {
  [[ -z $fp_proxy_pid ]] || fp_kill_tree "$fp_proxy_pid"
  [[ -z $fp_proxy_pid ]] || wait "$fp_proxy_pid" 2>/dev/null || true
  [[ -z $fp_sock ]] || rm -rf "$(dirname "$fp_sock")"
  fp_proxy_pid="" fp_sock=""
}

# fp_get takes an API path and an Accept header and prints the API server's answer, through the proxy, failing on any status but 200
fp_get() {
  local max=30
  [[ -z ${FP_QUICK:-} ]] || max=10
  max=$(fp_left "$max") || return 1
  if [[ -n ${FOOTPRINT_TRACE:-} ]]; then
    # the request and response headers, then the body as it came, whole
    curl -sS -v --fail --max-time "$max" --unix-socket "$fp_sock" -H "Accept: $2" "http://localhost$1" 2>>"$FOOTPRINT_TRACE" | tee -a "$FOOTPRINT_TRACE"
  else
    curl -sS --fail --max-time "$max" --unix-socket "$fp_sock" -H "Accept: $2" "http://localhost$1" 2>/dev/null
  fi
}

# fp_table takes an API list path, maybe with a labelSelector, a namespace and a kind, and prints one line per row, <kind> <namespace> <name> <type>,
# the type from a Type column, - without one; it fails on an answer that isn't a Table, so nothing else is ever read, and on rows with no Name column;
# an empty list's Table may come with no rows and no columns at all, as metrics-server answers
fp_table() {
  local sep='?'
  [[ $1 != *\?* ]] || sep='&'
  fp_get "$1${sep}includeObject=None" "$fp_table_accept" | jq -r --arg ns "$2" --arg kind "$3" '
    if .kind != "Table" then error("not a Table") else . end
    | if (.rows // []) == [] then empty else . end
    | (.columnDefinitions // [] | map(.name)) as $c | ($c | index("Name")) as $n | ($c | index("Type")) as $t
    | if $n == null then error("no Name column") else . end
    | .rows[] | [$kind, $ns, (.cells[$n] | tostring), (if $t == null then "-" else (.cells[$t] | tostring) end)] | join(" ")'
}

# fp_secrets takes a namespace and maybe a label selector, and prints <namespace> <name> <type> for each Secret there, from its Table alone
fp_secrets() {
  local path=/api/v1/namespaces/$1/secrets
  [[ -z ${2:-} ]] || path="$path?labelSelector=$(jq -rn --arg s "$2" '$s | @uri')"
  fp_table "$path" "$1" Secret | awk '{print $2, $3, $4}'
}

# fp_unreadable takes a raw folder and what couldn't be read there, and records it in unreadable.txt, which fails the check
fp_unreadable() { echo "$2" >>"$1/unreadable.txt"; }

# fp_grep takes grep arguments and runs them, succeeding when nothing matches too; only grep's own error, a status of 2, fails
fp_grep() {
  local rc=0
  grep "$@" || rc=$?
  ((rc <= 1))
}

# fp_list takes a file and kubectl get arguments and writes the list they print, or an empty list when the kind isn't served, like admission
# policies on an old cluster; a list that fails any other way is written nowhere and marked unreadable
fp_list() {
  local out=$1 err rc=0
  shift
  err=$(fp_k get "$@" -o json 2>&1 >"$out") || rc=$?
  ((rc != 0)) || return 0
  if [[ $err == *"the server doesn't have a resource type"* ]]; then
    echo '{"items":[]}' >"$out"
    return 0
  fi
  rm -f "$out"
  fp_unreadable "$(dirname "$out")" "$1"
}

# fp_list_meta takes a file and kubectl get arguments and writes the list they print cut to what the leftovers check reads:
# each object's kind, name, namespace, labels, owners and Helm annotations, a binding's subjects and a volume's claim, never data or a spec
# a list that can't be read is written nowhere and marked unreadable
fp_list_meta() {
  local out=$1
  shift
  fp_k get "$@" -o json 2>/dev/null | jq '{items: [.items[] | {kind, metadata: (.metadata | {name, namespace, uid, labels, ownerReferences,
      annotations: ((.annotations // {}) | with_entries(select(.key | startswith("meta.helm.sh/"))))}),
    subjects, roleRef, spec: (if .kind == "PersistentVolume" then {claimRef: .spec.claimRef, csi: {driver: .spec.csi.driver}} else null end)}]}' >"$out" ||
    { rm -f "$out"; fp_unreadable "$(dirname "$out")" "$1"; }
}

# fp_leftovers takes a label and the namespaces just uninstalled and deleted, and records what of SetDrift's is still anywhere on the cluster
# in leftovers.jsonl: the namespaces themselves, and anything SetDrift's labels, Helm, a binding or a claim ties to them
fp_leftovers() {
  local label=$1 scope=$2 raw kind sel ns rc=0
  raw=$fp_dir/raw-$label
  fp_raw=$raw
  rm -rf "$raw"
  mkdir -p "$raw"
  fp_read_deadline=$(($(date +%s) + ${FOOTPRINT_READ_SECONDS:-300}))
  : >"$raw/secrets.txt"
  : >"$raw/secrets-labeled.txt"
  : >"$raw/unreadable.txt"
  # the kinds whose fields tie them to SetDrift, read whole but cut, a binding's subjects and a volume's claim
  fp_list_meta "$raw/all-namespaces.json" namespaces
  fp_list_meta "$raw/all-rolebindings.json" rolebindings -A
  for kind in clusterrolebindings persistentvolumes; do
    fp_list_meta "$raw/all-$kind.json" "$kind"
  done
  # Secrets as Tables only, see fp_table: every one's namespace, name and type, then again for each SetDrift label, so a label marks it;
  # a namespace whose Secrets can't be read is recorded, and footprint.py counts it as a leftover; with no namespace list, none can be
  local nss=""
  if [[ ! -f $raw/all-namespaces.json ]]; then
    fp_unreadable "$raw" "Secret, no namespace list"
  elif ! nss=$(jq -r '.items[].metadata.name' "$raw/all-namespaces.json"); then
    fp_unreadable "$raw" "Secret, a namespace list that can't be read"
  fi
  if fp_proxy_up; then
    # then every kind the cluster serves, from discovery, as metadata alone, in every namespace at once; Secrets only as Tables, below,
    # and Events, a record of what happened, not a thing an uninstall leaves; a list that can't be read is recorded
    fp_sweep "$raw"
    for ns in $nss; do
      fp_secrets "$ns" >>"$raw/secrets.txt" || fp_unreadable "$raw" "Secret $ns"
      for sel in 'app.kubernetes.io/name in (setdrift-agent,setdrift-gatekeeper,setdrift-cloud-reader)' 'app.kubernetes.io/part-of=setdrift'; do
        fp_secrets "$ns" "$sel" >>"$raw/secrets-labeled.txt" || fp_unreadable "$raw" "Secret $ns"
      done
    done
    fp_proxy_down
  else
    fp_unreadable "$raw" "Secret *"
    fp_unreadable "$raw" "every kind, no proxy"
  fi
  fp_read_past "$raw"
  fp_read_deadline=""
  python3 -I -B "$fp_here/footprint.py" leftovers "$raw" "$label" "$scope" "$fp_namespaces" "$fp_dir/leftovers.jsonl" || rc=$?
  rm -rf "$raw"
  fp_raw=""
  return "$rc"
}

# fp_read_past takes a raw folder and, once fp_read_deadline has passed, records there that the reads stopped at it
fp_read_past() {
  [[ -z $fp_read_deadline ]] || fp_left 1 >/dev/null || fp_unreadable "$1" "every list not read in the ${FOOTPRINT_READ_SECONDS:-300}s the reads may take"
}

# fp_discover prints <API path> <resource> <kind> <namespaced> for every kind the cluster serves that can be listed and created,
# the preferred version of each group, and UNREADABLE <group/version> for a group whose kinds can't be read; it fails when the core kinds
# or the list of groups can't be read, or either is empty, as no cluster's is; a kind nothing can create, like metrics.k8s.io's PodMetrics,
# a view of the pods, holds nothing an uninstall could leave
fp_discover() {
  local gv gvs core sel='.resources[] | select((.name | contains("/") | not) and (.verbs | index("list")) and (.verbs | index("create"))) | "\($p) \(.name) \(.kind) \(.namespaced)"'
  core=$(fp_get /api/v1 application/json | jq -r --arg p /api/v1 "$sel") || return 1
  gvs=$(fp_get /apis application/json | jq -r '.groups[].preferredVersion.groupVersion') || return 1
  [[ -n $core && -n $gvs ]] || return 1
  echo "$core"
  for gv in $gvs; do
    fp_get "/apis/$gv" application/json | jq -r --arg p "/apis/$gv" "$sel" || echo "UNREADABLE $gv"
  done
}

# fp_list_partial takes an API list path, a kind and a file and writes the list as metadata alone, cut to what the leftovers check reads,
# each object's kind, name, namespace, labels, owners and Helm annotations; it fails on an answer that isn't metadata, so no spec or data is kept
fp_list_partial() {
  fp_get "$1" 'application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1' | jq --arg kind "$2" '
    if .kind != "PartialObjectMetadataList" then error("not metadata") else . end
    | {items: [(.items // [])[] | {kind: $kind, metadata: (.metadata | {name, namespace, uid, labels, ownerReferences,
        annotations: ((.annotations // {}) | with_entries(select(.key | startswith("meta.helm.sh/"))))})}]}' >"$3"
}

# fp_sweep takes a folder and writes all-sweep-<n>.json there for every kind fp_discover finds, as metadata alone, in every namespace at once,
# but Secrets, read only as Tables, and Events, a record of what happened, not a thing an uninstall leaves; it adds to unreadable.txt there
# each kind whose list can't be read, or discovery; it needs fp_proxy_up
fp_sweep() {
  local path res k n=0
  if fp_discover >"$1/kinds.txt"; then
    while read -r path res k _; do
      if [[ $path == UNREADABLE ]]; then
        fp_unreadable "$1" "the kinds of $res"
        continue
      fi
      [[ $k != Secret && $k != Event ]] || continue
      n=$((n + 1))
      fp_list_partial "$path/$res" "$k" "$1/all-sweep-$n.json" || { rm -f "$1/all-sweep-$n.json"; fp_unreadable "$1" "$k"; }
    done <"$1/kinds.txt"
  else
    fp_unreadable "$1" "discovery"
  fi
  fp_read_past "$1"
}

# fp_baseline writes baseline-uids.txt, the UID of every object on the cluster before the install, which can't be a leftover of it,
# like a kind node named for its cluster; a sweep that fails leaves it partial, so more is checked, never less
fp_baseline() {
  local raw=$fp_dir/raw-baseline
  rm -rf "$raw"
  mkdir -p "$raw"
  : >"$raw/unreadable.txt"
  fp_read_deadline=$(($(date +%s) + ${FOOTPRINT_READ_SECONDS:-300}))
  fp_list_meta "$raw/all-namespaces.json" namespaces
  fp_list_meta "$raw/all-rolebindings.json" rolebindings -A
  fp_list_meta "$raw/all-clusterrolebindings.json" clusterrolebindings
  fp_list_meta "$raw/all-persistentvolumes.json" persistentvolumes
  if fp_proxy_up; then
    fp_sweep "$raw"
    fp_proxy_down
  fi
  fp_read_deadline=""
  cat "$raw"/all-*.json | jq -r '.items[].metadata.uid // empty' | sort -u >"$fp_dir/baseline-uids.txt" || : >"$fp_dir/baseline-uids.txt"
  rm -rf "$raw"
}

# fp_ns_objects takes a namespace and a file of API list paths and kinds, and prints <kind> <namespace> <name> for every object there,
# each read as a Table with no object, or UNREADABLE <kind> for a list that can't be read
fp_ns_objects() {
  local ns=$1 path kind
  while read -r path kind; do
    if [[ $path == UNREADABLE ]]; then
      echo "UNREADABLE $kind $ns"
      continue
    fi
    fp_table "${path//@NS@/$ns}" "$ns" "$kind" | awk '{print $1, $2, $3}' || echo "UNREADABLE $kind $ns"
  done <"$2"
}

# fp_ns_leftovers takes a label and the namespaces just uninstalled, before anything else in them is deleted, and records in leftovers.jsonl
# every object still in them but the test's own: the default ServiceAccount, kube-root-ca.crt, setdrift-agent-enrollment and Events
# it looks again every 5 seconds for FOOTPRINT_LEFTOVER_SECONDS (120), since the garbage collector removes what an uninstall owned in its own time
fp_ns_leftovers() {
  local label=$1 scope=$2 raw ns gv deadline n
  raw=$fp_dir/raw-$label
  fp_raw=$raw
  rm -rf "$raw"
  mkdir -p "$raw"
  deadline=$(($(date +%s) + ${FOOTPRINT_LEFTOVER_SECONDS:-120}))
  # the reads stop here, past the looks again, so a slow pass can't run on
  fp_read_deadline=$((deadline + ${FOOTPRINT_READ_SECONDS:-300}))
  : >"$raw/paths.txt"
  if fp_proxy_up; then
    # every namespaced kind fp_discover finds, and UNREADABLE for a group whose kinds can't be read, or for discovery
    { fp_discover | awk '$1 == "UNREADABLE" {print "UNREADABLE", "kinds-of-" $2; next} $4 == "true" {print $1 "/namespaces/@NS@/" $2, $3}'; } >"$raw/paths.txt" ||
      echo "UNREADABLE discovery" >>"$raw/paths.txt"
    while :; do
      : >"$raw/objects.txt"
      for ns in ${scope//,/ }; do fp_ns_objects "$ns" "$raw/paths.txt" >>"$raw/objects.txt"; done
      fp_left 1 >/dev/null || echo "UNREADABLE every-list-not-read-in-${FOOTPRINT_READ_SECONDS:-300}s ${scope}" >>"$raw/objects.txt"
      n=$(python3 -I -B "$fp_here/footprint.py" ns-leftovers "$raw/objects.txt" "$label" "$scope" -) || { fp_proxy_down; return 1; }
      [[ $n != 0 ]] && (($(date +%s) + 5 < deadline)) || break
      sleep 5
    done
    fp_proxy_down
  else
    echo "UNREADABLE proxy ${scope}" >"$raw/objects.txt"
  fi
  fp_read_deadline=""
  python3 -I -B "$fp_here/footprint.py" ns-leftovers "$raw/objects.txt" "$label" "$scope" "$fp_dir/leftovers.jsonl" >/dev/null || return 1
  rm -rf "$raw"
  fp_raw=""
}

# fp_collect takes a label and writes inventory-<label>.json, everything SetDrift has on the cluster now
# each read that fails is recorded in the raw folder's unreadable.txt, which the inventory carries and the check fails on
fp_collect() {
  local label=$1 raw ns kind kinds cloudkinds present="" failed
  raw=$fp_dir/raw-$label
  fp_raw=$raw
  rm -rf "$raw"
  mkdir -p "$raw"
  : >"$raw/unreadable.txt"
  fp_list "$raw/namespaces.json" namespaces
  for kind in clusterroles clusterrolebindings customresourcedefinitions validatingwebhookconfigurations mutatingwebhookconfigurations \
    validatingadmissionpolicies validatingadmissionpolicybindings priorityclasses persistentvolumes nodes; do
    fp_list "$raw/$kind.json" "$kind"
  done
  [[ ! -f $raw/customresourcedefinitions.json ]] || mv "$raw/customresourcedefinitions.json" "$raw/crds.json"
  [[ ! -f $raw/persistentvolumes.json ]] || mv "$raw/persistentvolumes.json" "$raw/pvs.json"
  # Roles and RoleBindings in every namespace, since SetDrift could grant itself reads beyond its own namespace
  fp_list "$raw/roles.json" roles -A
  fp_list "$raw/rolebindings.json" rolebindings -A
  kinds="pods deployments statefulsets daemonsets jobs cronjobs serviceaccounts networkpolicies persistentvolumeclaims configmaps services ingresses leases"
  # the kinds of the cloud operators (ACK, Config Connector, Azure Service Operator), whose objects in SetDrift's namespaces would be cloud resources;
  # a list of kinds cut short only by a group that isn't a cloud operator's, like a metrics-server that isn't up, still names every one of them
  if ! fp_k api-resources --namespaced -o name >"$raw/api-resources.txt" 2>"$raw/api-resources.err"; then
    failed=$(sed -n 's/.*unable to retrieve the complete list of server APIs: //p' "$raw/api-resources.err")
    if [[ -z $failed ]] || grep -qE '(services\.k8s\.aws|cnrm\.cloud\.google\.com|azure\.com)/' <<<"$failed"; then
      fp_unreadable "$raw" "the cloud operators' kinds"
    fi
  fi
  cloudkinds=$(fp_grep -E '\.(services\.k8s\.aws|cnrm\.cloud\.google\.com|azure\.com)$' "$raw/api-resources.txt" | paste -sd, -)
  rm -f "$raw/api-resources.txt" "$raw/api-resources.err"
  # the namespaces there now, from the list above, so one not made yet is skipped; with no list, each is read
  [[ ! -f $raw/namespaces.json ]] || present=$(jq -r '.items[].metadata.name' "$raw/namespaces.json")
  : >"$raw/secrets.txt"
  # a proxy that doesn't start leaves fp_sock empty, and each namespace's Secrets are then marked unreadable below
  fp_proxy_up || fp_sock=""
  for kind in $kinds cloudoperators; do : >"$raw/ns-$kind.parts"; done
  for ns in ${fp_namespaces//,/ }; do
    [[ ! -f $raw/namespaces.json ]] || grep -qxF "$ns" <<<"$present" || continue
    for kind in $kinds; do
      if fp_k -n "$ns" get "$kind" -o json >"$raw/one.json" 2>/dev/null; then
        cat "$raw/one.json" >>"$raw/ns-$kind.parts"
      else
        fp_unreadable "$raw" "$kind in $ns"
      fi
    done
    if [[ -n $cloudkinds ]]; then
      if fp_k -n "$ns" get "$cloudkinds" -o json >"$raw/one.json" 2>/dev/null; then
        cat "$raw/one.json" >>"$raw/ns-cloudoperators.parts"
      else
        fp_unreadable "$raw" "the cloud operators' objects in $ns"
      fi
    fi
    # Secrets are read only as a Table with no object, see fp_table, so no value or annotation crosses the wire; one that can't be read marks the inventory
    if [[ -n $fp_sock ]]; then
      fp_secrets "$ns" >>"$raw/secrets.txt" || echo "$ns" >>"$raw/secrets-unreadable.txt"
    else
      echo "$ns" >>"$raw/secrets-unreadable.txt"
    fi
  done
  rm -f "$raw/one.json"
  fp_proxy_down
  for kind in $kinds cloudoperators; do
    jq -s '{items: (map(.items // []) | add // [])}' "$raw/ns-$kind.parts" >"$raw/ns-$kind.json"
    rm -f "$raw/ns-$kind.parts"
  done
  # CPU throttling from the kubelet's cAdvisor counters on each node running a SetDrift pod, only the two CFS counters of SetDrift's namespaces kept;
  # a node whose counters can't be read is marked, a container with no CPU limit has no counters, so none found is no failure
  local node nodes nsre
  nsre=$(tr ',' '|' <<<"$fp_namespaces")
  : >"$raw/cadvisor.txt"
  # only the nodes of pods that haven't finished, as the sampler reads, so a node a scale-down took with only finished Job pods on it isn't read
  nodes=$(jq -r '[.items[] | select(.status.phase != "Succeeded" and .status.phase != "Failed") | .spec.nodeName // empty] | unique | .[]' "$raw/ns-pods.json")
  for node in $nodes; do
    # tried twice more, a second apart, as the sampler's reads are, since end's quick reads try once and one 503 would mark it unreadable
    if fp_k get --raw "/api/v1/nodes/$node/proxy/metrics/cadvisor" >"$raw/node.txt" 2>/dev/null ||
      { sleep "${FP_CAD_RETRY_PAUSE:-1}"; fp_k get --raw "/api/v1/nodes/$node/proxy/metrics/cadvisor" >"$raw/node.txt" 2>/dev/null; } ||
      { sleep "${FP_CAD_RETRY_PAUSE:-1}"; fp_k get --raw "/api/v1/nodes/$node/proxy/metrics/cadvisor" >"$raw/node.txt" 2>/dev/null; }; then
      fp_grep -E '^container_cpu_cfs_(throttled_)?periods_total\{' "$raw/node.txt" | fp_grep -E "namespace=\"($nsre)\"" >>"$raw/cadvisor.txt" ||
        fp_unreadable "$raw" "the cAdvisor counters of node $node"
    else
      fp_unreadable "$raw" "the cAdvisor counters of node $node"
    fi
    rm -f "$raw/node.txt"
  done
  # checking if the cluster serves the metrics API, if so usage can be sampled; usage a budget sets with nothing sampled fails the check
  if fp_k get --raw /apis/metrics.k8s.io/v1beta1 >/dev/null 2>&1; then touch "$raw/metrics-api"; fi
  local rc=0
  python3 -I -B "$fp_here/footprint.py" reduce "$raw" "$label" "$fp_namespaces" "$fp_dir/inventory-$label.json" || rc=$?
  # the raw lists go once reduced, or once reduce failed, they hold ConfigMap data and pod specs nobody needs kept
  rm -rf "$raw"
  fp_raw=""
  return "$rc"
}

# fp_proxy_dirs_gone removes each proxy socket folder named in proxy-dirs.txt, one fp_proxy_up made under /tmp, for a collection that was stopped
fp_proxy_dirs_gone() {
  local d
  [[ -f $fp_dir/proxy-dirs.txt ]] || return 0
  while read -r d; do
    # only a folder mktemp named, so no line with a / or .. after its name reaches rm -rf
    if [[ $d =~ ^/tmp/fp-proxy\.[A-Za-z0-9]+$ ]]; then rm -rf "$d"; fi
  done <"$fp_dir/proxy-dirs.txt"
}

# fp_end_inventory takes the last inventory in the background and waits for it until the end's deadline, a Unix time
# on the deadline it stops the collection and every kubectl call under it and removes what they left, so the footprint comes from the earlier inventories
fp_end_inventory() {
  local deadline=$1 pid
  (FP_QUICK=1 fp_collect end) >/dev/null 2>&1 &
  pid=$!
  while kill -0 "$pid" 2>/dev/null && (($(date +%s) < deadline)); do
    sleep 1
  done
  if kill -0 "$pid" 2>/dev/null; then
    say "footprint: the end inventory ran past its deadline, measuring from the earlier inventories"
    fp_kill_tree "$pid"
    wait "$pid" 2>/dev/null || true
    # its children may still be finishing a call, their writes land in the raw folder removed here
    rm -rf "$fp_dir/raw-end" "$fp_dir/inventory-end.json"
    fp_proxy_dirs_gone
    return 0
  fi
  # one that stopped with an error, not on its deadline, measured nothing it was asked to, so it's recorded in failed.txt and fails the check
  local rc=0
  wait "$pid" 2>/dev/null || rc=$?
  if ((rc != 0)); then
    say "footprint: the end inventory stopped with an error (status $rc), measuring from the earlier inventories"
    echo "the end inventory, which stopped with an error (status $rc)" >>"$fp_dir/failed.txt"
    rm -rf "$fp_dir/raw-end" "$fp_dir/inventory-end.json"
  fi
}

# the record kept of each Job and each pod the watches see, so a Job that starts and is deleted between inventories, like a Helm hook, still counts
# shellcheck disable=SC2016 # jq's own $ stays in single quotes
fp_job_filter='select(.metadata.uid) | {uid: .metadata.uid, name: (.metadata.namespace + "/" + .metadata.name),
  cronjob: ([.metadata.ownerReferences[]? | select(.kind == "CronJob") | .name][0] // ""),
  start: (.status.startTime // null | if . then fromdateiso8601 else null end),
  end: (.status.completionTime // null | if . then fromdateiso8601 else null end),
  succeeded: (.status.succeeded // 0), failed: (.status.failed // 0)}'
fp_pod_filter='select(.metadata.uid) | {uid: .metadata.uid, name: (.metadata.namespace + "/" + .metadata.name),
  job: ([.metadata.ownerReferences[]? | select(.kind == "Job") | .name][0] // ""), phase: .status.phase,
  containers: [((.status.initContainerStatuses // []) + (.status.containerStatuses // []))[] | {name, restarts: (.restartCount // 0),
    id: (.containerID // ""), lastId: (.lastState.terminated.containerID // ""),
    lastStarted: (.lastState.terminated.startedAt // null | if . then (try fromdateiso8601 catch null) else null end),
    reason: (.state.terminated.reason // ""), exitCode: (.state.terminated.exitCode // null), lastReason: (.lastState.terminated.reason // ""),
    started: (.state.terminated.startedAt // null | if . then (try fromdateiso8601 catch null) else null end),
    runStarted: (.state.running.startedAt // null | if . then (try fromdateiso8601 catch null) else null end),
    finished: (.state.terminated.finishedAt // null | if . then (try fromdateiso8601 catch null) else null end),
    lastFinished: (.lastState.terminated.finishedAt // null | if . then (try fromdateiso8601 catch null) else null end)}],
  limits: [((.spec.initContainers // []) + (.spec.containers // []))[] | {name, cpu: (.resources.limits.cpu // null), memory: (.resources.limits.memory // null)}]}'

# fp_watch takes a kind, a namespace, a file and a jq filter, and writes a record of each change the API server sends until the stop file
# each watch ends after 5 minutes and starts again, so a dropped connection is picked up
# a watch, and the sampler, stop too once the footprint folder is gone, so a run folder removed by hand leaves nothing running
# a watch that fails, not one that ends on its timeout or is stopped, is recorded in watch-errors.txt with kubectl's first line, which fails the check,
# and so is one whose records jq couldn't read, or whose status went unrecorded
fp_watch() {
  local kind=$1 ns=$2 out=$3 filter=$4 err rc jrc
  err=$fp_dir/watch-$kind-$ns.err
  while [[ -d $fp_dir && ! -f $fp_dir/stop ]]; do
    # each side keeps its own status, whatever set -e would do
    { fp_timeout 320 kubectl --context "$fp_context" --request-timeout=300s -n "$ns" get "$kind" --watch -o json 2>"$err" && echo 0 >"$err.rc" || echo $? >"$err.rc"; } |
      { jq -c --unbuffered "$filter" >>"$out" 2>"$err.jq" && echo 0 >"$err.jqrc" || echo $? >"$err.jqrc"; }
    rc=$(cat "$err.rc" 2>/dev/null || echo unrecorded)
    jrc=$(cat "$err.jqrc" 2>/dev/null || echo unrecorded)
    # 143 and 137 are a TERM or KILL from fp_timeout or the sampler's stop
    if [[ -d $fp_dir && ! -f $fp_dir/stop ]]; then
      if [[ $rc != 0 && $rc != 143 && $rc != 137 ]]; then
        echo "the $kind watch in $ns failed: $(head -1 "$err" 2>/dev/null | cut -c1-160) (status $rc)" >>"$fp_dir/watch-errors.txt"
      fi
      if [[ $jrc != 0 && $jrc != 143 && $jrc != 137 ]]; then
        echo "the $kind watch's records in $ns, which jq couldn't read (status $jrc): $(head -1 "$err.jq" 2>/dev/null | cut -c1-160)" >>"$fp_dir/watch-errors.txt"
      fi
    fi
    rm -f "$err" "$err.rc" "$err.jq" "$err.jqrc"
    sleep 2
  done
}

# fp_cadvisor_lines takes a sample's time and a namespace pattern and reads the kubelet's cAdvisor text on stdin, printing
# <time> <cAdvisor ms or -> <metric> <namespace> <pod> <container> <cgroup id> <value> for each SetDrift container's CPU seconds, memory working set
# and container_memory_max_usage_bytes, which counts page cache and is only shown, never checked, and nothing else
# shellcheck disable=SC2016 # awk's own $ stays in single quotes
fp_cadvisor_awk='
function lv(s, k,   p, r) { p = index(s, "," k "=\""); if (!p) return ""; r = substr(s, p + length(k) + 3); return substr(r, 1, index(r, "\"") - 1) }
/^container_(cpu_usage_seconds_total|memory_working_set_bytes|memory_max_usage_bytes)\{/ {
  i = index($0, "{"); j = index($0, "}"); m = substr($0, 1, i - 1); lab = "," substr($0, i + 1, j - i - 1)
  ns = lv(lab, "namespace"); pod = lv(lab, "pod"); c = lv(lab, "container"); id = lv(lab, "id"); cpu = lv(lab, "cpu")
  if (c == "" || c == "POD" || pod == "" || ns !~ nsre || (cpu != "" && cpu != "total")) next
  if (id == "") id = "-"
  n = split(substr($0, j + 1), f, " "); if (n < 1) next
  print t, (n >= 2 ? f[2] : "-"), m, ns, pod, c, id, f[1]
}'
fp_cadvisor_lines() { awk -v t="$1" -v nsre="^($2)\$" "$fp_cadvisor_awk"; }

# fp_cadvisor_read takes a sample's time and adds each SetDrift container's cAdvisor reading on every node running a SetDrift pod to cadvisor-samples.txt,
# read-only, through the API server's node proxy; only the nodes of pods that haven't finished are read, since a Succeeded or Failed pod has no
# running container, and a node holding only those can go in a normal scale-down
# each pod list and node read that fails is tried again FP_CAD_RETRIES times (2), FP_CAD_RETRY_PAUSE seconds apart (1), within the tick:
# each try stops at 12 seconds, and no retry starts once the tick has run two intervals, 10 seconds at least, so a node that only times out, as one whose VM went,
# can't stretch the time between reads into a stall for every container; each retry is kept in sampler.log and cadvisor-retries.txt; a read that still fails writes nothing for that node, so no reading is cut short,
# and writes <time> <node>, or <time> pods of <namespace>, to cadvisor-failed.txt, so that time is unmeasured, never a 0;
# a node that the API then says is gone, NotFound or being deleted, is written to cadvisor-gone.txt instead, see footprint.py's coverage bound
# each pod list that succeeded is kept in cadvisor-pods.txt as <time> <namespace> <pod>=<node>..., which ties each failed read to its pods
# it fails when a read failed; a gone node isn't a failure here, footprint.py decides it from whether its pods ended
# fp_cad_deadline, when set, is the Unix time its calls stop at, as end's deadline; a call it leaves no time for fails
fp_cad_deadline=""
fp_cad_secs() {
  local left
  [[ -n $fp_cad_deadline ]] || { echo 12; return 0; }
  left=$((fp_cad_deadline - $(date +%s)))
  ((left > 0)) || return 1
  echo $((left < 12 ? left : 12))
}
# fp_cad_try takes a sample's time, what it reads, an output file and a command, and runs the command into the file, again on a failure
fp_cad_try() {
  local t=$1 what=$2 out=$3 try secs fp_cad_budget=$((2 * ${FOOTPRINT_CADVISOR_INTERVAL:-5}))
  shift 3
  ((fp_cad_budget >= 10)) || fp_cad_budget=10
  for ((try = 0; try <= ${FP_CAD_RETRIES:-2}; try++)); do
    if ((try > 0)); then
      if (($(date +%s) - t >= fp_cad_budget)); then
        echo "footprint: $what at $t failed, and the tick has no time left for retry $try" >>"$fp_dir/sampler.log"
        return 1
      fi
      echo "footprint: $what at $t failed, retry $try of ${FP_CAD_RETRIES:-2}" >>"$fp_dir/sampler.log"
      echo "$t $what" >>"$fp_dir/cadvisor-retries.txt"
      sleep "${FP_CAD_RETRY_PAUSE:-1}"
    fi
    secs=$(fp_cad_secs) || return 1
    fp_timeout "$secs" "$@" >"$out" 2>/dev/null && return 0
  done
  return 1
}
# fp_cad_pods takes a namespace and prints <pod>=<node> for each of its pods that has a node and hasn't finished
fp_cad_pod_filter='.items[] | select(.status.phase != "Succeeded" and .status.phase != "Failed") | select(.spec.nodeName) | .metadata.name + "=" + .spec.nodeName'
fp_cad_pods() {
  kubectl --context "$fp_context" --request-timeout=10s -n "$1" get pods -o json | jq -r "$fp_cad_pod_filter"
}
# fp_cad_gone takes a node and succeeds when the API says it's gone: NotFound, or a deletionTimestamp; any other answer, or none, isn't proof
fp_cad_gone() {
  local out
  if out=$(fp_timeout 15 kubectl --context "$fp_context" --request-timeout=10s get node "$1" -o 'jsonpath={.metadata.deletionTimestamp}' 2>&1); then
    [[ -n $out ]]
  else
    [[ $out == *"(NotFound)"* ]]
  fi
}
fp_cadvisor_read() {
  local t=$1 nsre nodes="" ns node rc=0 tmp=$fp_dir/cadvisor-node.tmp listed
  nsre=$(tr ',' '|' <<<"$fp_namespaces")
  for ns in ${fp_namespaces//,/ }; do
    if fp_cad_try "$t" "pods of $ns" "$tmp" fp_cad_pods "$ns"; then
      listed=$(tr '\n' ' ' <"$tmp")
      echo "$t $ns ${listed% }" >>"$fp_dir/cadvisor-pods.txt"
      nodes+=$'\n'$(sed 's/.*=//' "$tmp")
    else
      echo "footprint: the pods of $ns at $t couldn't be read for cAdvisor" >>"$fp_dir/sampler.log"
      # the nodes of that namespace's pods went unread at that time, so no usage total is given then
      echo "$t pods of $ns" >>"$fp_dir/cadvisor-failed.txt"
      rc=1
    fi
  done
  for node in $(sort -u <<<"$nodes"); do
    if fp_cad_try "$t" "node $node" "$tmp" kubectl --context "$fp_context" --request-timeout=10s get --raw "/api/v1/nodes/$node/proxy/metrics/cadvisor"; then
      fp_cadvisor_lines "$t" "$nsre" <"$tmp" >>"$fp_dir/cadvisor-samples.txt" || rc=1
    elif fp_cad_gone "$node"; then
      echo "footprint: node $node's cAdvisor at $t couldn't be read, and the node is gone" >>"$fp_dir/sampler.log"
      echo "$t $node" >>"$fp_dir/cadvisor-gone.txt"
    else
      echo "footprint: node $node's cAdvisor at $t couldn't be read" >>"$fp_dir/sampler.log"
      echo "$t $node" >>"$fp_dir/cadvisor-failed.txt"
      rc=1
    fi
  done
  rm -f "$tmp"
  return "$rc"
}

# fp_top_loop takes the sampler's deadline and writes the metrics API's windowed average of each namespace every FOOTPRINT_INTERVAL seconds (30)
# until the stop file; a sample that fails is logged with its time in sampler.log and samples-failed.txt, so the metrics API's total isn't given then;
# usage a budget sets with no sample at all fails the check
fp_top_loop() {
  local deadline=$1 t ns slept
  while [[ -d $fp_dir && ! -f $fp_dir/stop ]] && (($(date +%s) < deadline)); do
    t=$(date +%s)
    for ns in ${fp_namespaces//,/ }; do
      fp_timeout 40 kubectl --context "$fp_context" --request-timeout=30s top pod -n "$ns" --containers --no-headers 2>/dev/null |
        awk -v t="$t" -v ns="$ns" 'NF == 4 {print t, ns, $1, $2, $3, $4}' >>"$fp_dir/samples.txt" || {
        echo "footprint: the usage sample of $ns at $t failed" >>"$fp_dir/sampler.log"
        echo "$t $ns" >>"$fp_dir/samples-failed.txt"
      }
    done
    slept=$(($(date +%s) - t))
    while ((slept < ${FOOTPRINT_INTERVAL:-30})) && [[ -d $fp_dir && ! -f $fp_dir/stop ]]; do
      sleep 1
      slept=$((slept + 1))
    done
  done
}

# fp_sample runs until end touches the stop file, FOOTPRINT_MAX_HOURS pass or the cluster hasn't answered for FOOTPRINT_UNREACHABLE_SECONDS,
# writing each SetDrift container's cAdvisor reading every FOOTPRINT_CADVISOR_INTERVAL seconds (5), the metrics API's windowed average every
# FOOTPRINT_INTERVAL (30) as a fallback, and, through watches, every Job and pod change
fp_sample() {
  local deadline t ns slept last_ok watchers=() w tick=${FOOTPRINT_CADVISOR_INTERVAL:-5}
  deadline=$(($(date +%s) + ${FOOTPRINT_MAX_HOURS:-6} * 3600))
  last_ok=$(date +%s)
  for ns in ${fp_namespaces//,/ }; do
    fp_watch jobs "$ns" "$fp_dir/jobs.jsonl" "$fp_job_filter" &
    watchers+=($!)
    fp_watch pods "$ns" "$fp_dir/pods.jsonl" "$fp_pod_filter" &
    watchers+=($!)
  done
  # the metrics API's samples run on their own clock, so a slow or restarting metrics-server never stretches the time between cAdvisor reads
  fp_top_loop "$deadline" &
  watchers+=($!)
  while [[ -d $fp_dir && ! -f $fp_dir/stop ]] && (($(date +%s) < deadline)); do
    t=$(date +%s)
    if fp_timeout 15 kubectl --context "$fp_context" --request-timeout=10s get --raw /readyz >/dev/null 2>&1; then
      last_ok=$t
    elif ((t - last_ok >= ${FOOTPRINT_UNREACHABLE_SECONDS:-600})); then
      echo "footprint: the cluster hasn't answered for $((t - last_ok))s, the sampler stops" >>"$fp_dir/sampler.log"
      echo "the sampler, stopped at $t when the cluster hadn't answered for $((t - last_ok))s" >>"$fp_dir/sampler-stopped.txt"
      break
    fi
    # a cAdvisor read or pod list that fails after its retries is logged and kept with its time in cadvisor-failed.txt, which gives no total then
    # and counts against footprint.py's coverage bound; a container with no reading at all is named in the report; the sampler stops,
    # which fails the check, once the cluster hasn't answered for FOOTPRINT_UNREACHABLE_SECONDS
    fp_cadvisor_read "$t" || true
    slept=$(($(date +%s) - t))
    while ((slept < tick)) && [[ -d $fp_dir && ! -f $fp_dir/stop ]]; do
      sleep 1
      slept=$((slept + 1))
    done
  done
  # a sampler that ran out its hours stopped measuring before the run ended, unless end stopped it
  if [[ -d $fp_dir && ! -f $fp_dir/stop ]] && (($(date +%s) >= deadline)); then
    echo "the sampler, stopped after FOOTPRINT_MAX_HOURS (${FOOTPRINT_MAX_HOURS:-6})" >>"$fp_dir/sampler-stopped.txt"
  fi
  for w in "${watchers[@]}"; do fp_kill_tree "$w"; done
  # anything left in the group, a call whose parent already went, the supervisor stops once this ends
}

# fp_load_at takes a run folder and reads the settings begin wrote into its footprint folder
fp_load_at() {
  fp_dir=$1/footprint
  fp_load
}

# fp_env_ok takes a value and succeeds when run.env can hold it as it is: letters, digits and . _ : @ / , + = -
fp_env_ok() { [[ $1 =~ ^[A-Za-z0-9._:@/,+=-]*$ ]]; }

# fp_load reads the settings begin wrote into the footprint folder, read as text, never run: each line one of begin's names, =, and a value
# of letters, digits and . _ : @ / , + = -, which a context, namespaces, a cloud, a cluster or a session id are; any other line refuses
# the whole file before a setting is taken, so a folder's file can't run anything in this shell, and a cut or changed one reads as none
fp_load() {
  local line key value keys=() values=()
  [[ -f $fp_dir/run.env ]] || return 1
  # read as text line by line, not sourced as it was before, so a changed run.env can't run a command in this shell
  while IFS= read -r line || [[ -n $line ]]; do
    [[ -n $line ]] || continue
    key=${line%%=*} value=${line#*=}
    [[ $line == *=* ]] || return 1
    case $key in fp_context | fp_namespaces | fp_cloud | fp_cluster | fp_session) ;; *) return 1 ;; esac
    fp_env_ok "$value" || return 1
    keys+=("$key") values+=("$value")
  done <"$fp_dir/run.env"
  ((${#keys[@]})) || return 1
  # every line passed, so only now is a setting taken, all of them or none
  local i
  for i in "${!keys[@]}"; do printf -v "${keys[$i]}" '%s' "${values[$i]}"; done
}

# fp_sampler_alive takes a footprint folder and succeeds when its sampler runs: the pid it recorded is a number above 1
# and that process is footprint.sh sample --keep with this folder's run folder, not another run's sampler or a reused pid
fp_sampler_alive() {
  local pid command
  pid=$(cat "$1/sampler.pid" 2>/dev/null || true)
  [[ $pid =~ ^[0-9]+$ ]] && ((pid > 1)) || return 1
  command=$(ps -ww -p "$pid" -o command= 2>/dev/null || true)
  [[ $command == *"footprint.sh sample --keep $(dirname "$1")" ]]
}

# fp_group_alive takes a process group and succeeds when a process in it still runs, a zombie counts as gone
fp_group_alive() {
  local pids
  pids=$(pgrep -g "$1" 2>/dev/null || true)
  # shellcheck disable=SC2086 # one pid per word
  [[ -n $pids ]] && fp_any_alive $pids
}

# fp_kill_group takes a sampler's pid, which leads its own process group, and stops everything in that group: TERM, then FP_KILL_GRACE seconds (3),
# then KILL; it succeeds only once nothing in the group runs
fp_kill_group() {
  local left
  fp_group_alive "$1" || return 0
  kill -TERM -- "-$1" 2>/dev/null || true
  kill -CONT -- "-$1" 2>/dev/null || true
  left=$((${FP_KILL_GRACE:-3} * 10))
  while ((left > 0)) && fp_group_alive "$1"; do
    sleep 0.1
    left=$((left - 1))
  done
  kill -KILL -- "-$1" 2>/dev/null || true
  for left in 1 2 3 4 5 6 7 8 9 10; do
    fp_group_alive "$1" || return 0
    sleep 0.2
  done
  return 1
}

# fp_stop_sampler stops the sampler and every process under it, grandchildren too, by its process group
# a sampler that isn't running when end stops it, with no record of why it stopped, died mid-run and measured less, so it's recorded in failed.txt;
# anything of its group still running once it's stopped is recorded too, since it could still write to the footprint folder
# with quiet, for another session's folder, it records nothing there but the stop file
fp_stop_sampler() {
  local pid alive="" quiet=${1:-}
  pid=$(cat "$fp_dir/sampler.pid" 2>/dev/null || true)
  if fp_sampler_alive "$fp_dir"; then
    alive=1
  elif [[ -z $quiet && ! -f $fp_dir/stop && ! -s $fp_dir/sampler-stopped.txt ]]; then
    echo "the sampler, which wasn't running at the end and left no reason" >>"$fp_dir/failed.txt"
  fi
  touch "$fp_dir/stop"
  # only a group this run's sampler led: its pid checked by fp_sampler_alive, or, once it's gone, a member still running footprint.sh sample for this run
  [[ $pid =~ ^[0-9]+$ ]] && ((pid > 1)) || return 0
  [[ -n $alive ]] || fp_group_ours "$pid" || return 0
  # the sampler sees the stop file within a second or two and stops its watches; one stuck in a kubectl call is stopped with its group
  for _ in 1 2 3 4 5; do fp_sampler_alive "$fp_dir" || break; sleep 1; done
  fp_kill_group "$pid" || [[ -n $quiet ]] || echo "the sampler's processes, which were still running after a KILL" >>"$fp_dir/failed.txt"
}

# fp_group_ours takes a process group and succeeds when a process in it runs footprint.sh sample for this run folder
fp_group_ours() {
  local p
  for p in $(pgrep -g "$1" 2>/dev/null || true); do
    [[ $(ps -ww -p "$p" -o command= 2>/dev/null || true) != *"footprint.sh sample --keep $(dirname "$fp_dir")" ]] || return 0
  done
  return 1
}

# fp_uid prints the UID of the cluster's kube-system namespace, which tells one cluster from another of the same name, or nothing after three tries
fp_uid() {
  local uid="" try
  for try in 1 2 3; do
    uid=$(fp_timeout 25 kubectl --context "$fp_context" --request-timeout=20s get namespace kube-system -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
    [[ -z $uid ]] || break
    ((try == 3)) || sleep "${FP_UID_PAUSE:-2}"
  done
  echo "$uid"
}

cmd=${1:-}
[[ -n $cmd ]] || fp_usage
shift
label=""
if [[ $cmd == mark ]]; then
  label=${1:?mark takes a label, like after-install}
  shift
fi
fp_context="" fp_namespaces="" fp_keep="" fp_cloud="" fp_cluster="" fp_scope="" fp_stage=cluster fp_owner=""
while (($#)); do
  case $1 in
    --context) fp_context=$2 ;;
    --namespaces) fp_namespaces=$2 fp_scope=$2 ;;
    --keep) fp_keep=$2 ;;
    --cloud) fp_cloud=$2 ;;
    --cluster) fp_cluster=$2 ;;
    --stage) fp_stage=$2 ;;
    --owner) fp_owner=$2 ;;
    *) fp_usage ;;
  esac
  shift 2
done
[[ -z $fp_owner ]] || { [[ $fp_owner =~ ^[0-9]+$ ]] && ((fp_owner > 1)); } || fp_usage
fp_cluster=${fp_cluster:-$fp_context}
# the run folder begin made with --keep auto, remembered per cluster for the commands after it
fp_pointer=$fp_cache/footprint-current-${fp_cluster:-none}
# the pointer holds the run folder on its first line and the session id begin gave it on its second; fp_pointed is set when a command found its folder by it
fp_pointed="" fp_pointer_session=""
if [[ -z $fp_keep && -n $fp_cluster && $cmd != begin && -f $fp_pointer ]]; then
  fp_keep=$(sed -n 1p "$fp_pointer")
  fp_pointer_session=$(sed -n 2p "$fp_pointer")
  fp_pointed=1
fi
budget=${FOOTPRINT_BUDGET:-$fp_here/footprint-budget.yaml}
# a trace inside the e2e cache or the run folder would go out with a failed run's artifacts, see the header, so it's refused before anything
# is read from the cluster, once the run folder is known, the pointer's too; the path itself is checked, not only its folder: a symlink or a
# file with another hard link could be written through to anywhere, and the comparison ignores case, as macOS's disk does, so failing closed
if [[ -n ${FOOTPRINT_TRACE:-} ]]; then
  fp_lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }
  fp_trace_refuse() { say "footprint: FOOTPRINT_TRACE $FOOTPRINT_TRACE $1"; fp_exit 2; }
  [[ ! -L $FOOTPRINT_TRACE ]] || fp_trace_refuse "is a symlink, which could write the trace anywhere; give the file itself"
  fp_trace_name=$(basename "$FOOTPRINT_TRACE")
  [[ $fp_trace_name != . && $fp_trace_name != .. && ! -d $FOOTPRINT_TRACE ]] || fp_trace_refuse "is a folder; give a file"
  if [[ -e $FOOTPRINT_TRACE ]]; then
    [[ -f $FOOTPRINT_TRACE ]] || fp_trace_refuse "isn't a regular file"
    fp_links=$(stat -c %h "$FOOTPRINT_TRACE" 2>/dev/null || stat -f %l "$FOOTPRINT_TRACE" 2>/dev/null) || fp_links=""
    [[ $fp_links == 1 ]] || fp_trace_refuse "has another hard link, or its links can't be read, so it could be written to inside a run folder"
  fi
  fp_trace_dir=$(cd "$(dirname "$FOOTPRINT_TRACE")" 2>/dev/null && pwd -P) || { say "footprint: FOOTPRINT_TRACE's folder $(dirname "$FOOTPRINT_TRACE") doesn't exist"; fp_exit 2; }
  fp_trace_real=$(fp_lower "${fp_trace_dir%/}/$fp_trace_name")
  # a folder that isn't there yet is compared as written, made absolute, so on a disk that keeps case its other-case twin is refused too
  for fp_up in "$fp_cache" "$fp_keep"; do
    [[ -n $fp_up ]] || continue
    if [[ -d $fp_up ]]; then
      fp_up_real=$(cd "$fp_up" && pwd -P) || fp_trace_refuse "can't be checked against $fp_up, whose path can't be resolved"
    else
      # its nearest folder that is there, resolved as the trace's is, then the rest as written
      fp_up_rest="" fp_up_base=$fp_up
      [[ $fp_up_base == /* ]] || fp_up_base=$PWD/$fp_up_base
      fp_up_base=${fp_up_base%/}
      while [[ -n $fp_up_base && ! -d $fp_up_base ]]; do
        fp_up_rest=/${fp_up_base##*/}$fp_up_rest
        fp_up_base=${fp_up_base%/*}
      done
      fp_up_real=$(cd "${fp_up_base:-/}" && pwd -P) || fp_trace_refuse "can't be checked against $fp_up, whose path can't be resolved"
      fp_up_real=${fp_up_real%/}$fp_up_rest
    fi
    fp_up_real=$(fp_lower "${fp_up_real%/}")
    case $fp_trace_real in
      "$fp_up_real" | "$fp_up_real"/*) fp_trace_refuse "is inside $fp_up, which a failed run's artifacts upload; put the trace outside it" ;;
    esac
  done
  (umask 077 && : >>"$FOOTPRINT_TRACE")
  chmod 600 "$FOOTPRINT_TRACE"
fi

# fp_pointer_refused, for a folder found by the pointer, prints why it can't be this session's measurement, or nothing when it can:
# the pointer must name a session, the folder must hold that session's settings and its begin's data, and the cluster must be the one it measured
fp_pointer_refused() {
  local keep=$fp_keep env_session="" rec_uid now_uid
  if [[ -z $fp_pointer_session ]]; then
    echo "the pointer $fp_pointer names no session, as one left before session ids does; delete it once"
    return 0
  fi
  if [[ ! -d $keep/footprint ]]; then
    echo "the pointer $fp_pointer names $keep, which has no footprint folder"
    return 0
  fi
  env_session=$(fp_dir=$keep/footprint; fp_load >/dev/null 2>&1 && echo "${fp_session:-}") || true
  if [[ $env_session != "$fp_pointer_session" ]]; then
    echo "the pointer $fp_pointer is session ${fp_pointer_session}'s, but $keep holds session ${env_session:-none}'s"
    return 0
  fi
  if [[ ! -s $keep/footprint/run.json || ! -s $keep/footprint/inventory-begin.json ]]; then
    echo "$keep has no run.json or begin inventory, so session $fp_pointer_session's begin measured nothing"
    return 0
  fi
  rec_uid=$(jq -r '.cluster_uid // ""' "$keep/footprint/run.json" 2>/dev/null || true)
  now_uid=$(fp_timeout 15 kubectl --context "$fp_context" --request-timeout=10s get namespace kube-system -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  if [[ -z $rec_uid || -z $now_uid ]]; then
    echo "the cluster's UID can't be read (${now_uid:-unread} now, ${rec_uid:-unread} at begin), so $keep can't be shown to be this cluster's"
  elif [[ $rec_uid != "$now_uid" ]]; then
    echo "$keep measured another cluster named $fp_cluster (UID $rec_uid, this one is $now_uid)"
  fi
}

# fp_pointer_check, for a folder found by the pointer, reads its settings and fails with the reason when fp_pointer_refused refuses it
fp_pointer_check() {
  local why
  [[ -n $fp_pointed ]] || return 0
  # the context to read the UID with is the folder's own, from its settings
  if [[ -d $fp_keep/footprint ]]; then fp_dir=$fp_keep/footprint; fp_load 2>/dev/null || true; fi
  why=$(fp_pointer_refused)
  [[ -n $why ]] || return 0
  fp_breach=1
  say "footprint: FAILED: $why, so nothing was checked"
  fp_exit 1
}

case $cmd in
  begin)
    [[ -n $fp_context && -n $fp_namespaces && -n $fp_keep && -n $fp_cloud ]] || fp_usage
    for v in "$fp_context" "$fp_namespaces" "$fp_cloud" "$fp_cluster"; do
      fp_env_ok "$v" || { say "footprint: $v has a character a context, namespace, cloud or cluster name doesn't, so begin can't record it"; fp_exit 2; }
    done
    uid=$(fp_uid)
    # checking if a footprint begun with --keep auto still samples, if so it goes on, since make e2e-ready runs before each EKS step
    # only on the same cluster: a cluster made again under the same name has another kube-system UID, and the old measurement is stopped
    if [[ $fp_keep == auto && -f $fp_pointer ]]; then
      old=$(sed -n 1p "$fp_pointer")
      old_session=$(sed -n 2p "$fp_pointer")
      # joined only when the pointer is the session its folder holds, see fp_pointer_refused
      if [[ -n $old_session && $(fp_dir=$old/footprint; fp_load >/dev/null 2>&1 && echo "${fp_session:-}") == "$old_session" ]] && fp_sampler_alive "$old/footprint"; then
        old_uid=$(jq -r '.cluster_uid // ""' "$old/footprint/run.json" 2>/dev/null || true)
        if [[ -n $uid && $old_uid == "$uid" ]]; then
          say "footprint: already measuring $fp_cluster in $old"
          fp_exit 0
        fi
        # a UID that can't be read either side can't tell the clusters apart, so the measurement going on is kept
        if [[ -z $uid || -z $old_uid ]]; then
          say "footprint: can't read $fp_cluster's UID, going on with the measurement in $old"
          fp_exit 0
        fi
        say "footprint: $old measured another cluster named $fp_cluster, stopping it and starting again"
        touch "$old/footprint/stop"
      fi
    fi
    # an old pointer not joined is forgotten now, so a begin that fails from here leaves no pointer to an earlier session's folder
    if [[ $fp_keep == auto && -f $fp_pointer ]]; then
      say "footprint: forgetting $(sed -n 1p "$fp_pointer"), an earlier session's measurement this begin doesn't join"
      rm -f "$fp_pointer"
    fi
    run_kind=""
    if [[ $fp_keep == auto ]]; then
      fp_keep=$fp_cache/$fp_cloud-footprint-$(date -u +%Y%m%dT%H%M%SZ)
    fi
    # the kind of run, the run folder's name without its time, and the steps it ran, so only like runs are diffed
    run_kind=$(basename "$fp_keep" | sed -E 's/-[0-9]{8}T[0-9]{6}Z$//')${E2E_STEPS:++$(basename "${E2E_STEPS%.sh}")}
    fp_dir=$fp_keep/footprint
    mkdir -p "$fp_dir"
    rm -f "$fp_dir/stop"
    # the session id ties the folder to the pointer naming it, so an end can't measure a folder another session's pointer left
    fp_session=$(date -u +%Y%m%dT%H%M%SZ)-$$-$RANDOM$RANDOM
    # as they are, each checked by fp_env_ok at the start, which fp_load reads as text; printf %q differs across bash versions, 3.2 escapes a comma
    printf 'fp_context=%s\nfp_namespaces=%s\nfp_cloud=%s\nfp_cluster=%s\nfp_session=%s\n' "$fp_context" "$fp_namespaces" "$fp_cloud" "$fp_cluster" "$fp_session" >"$fp_dir/run.env"
    # remembered as soon as the folder exists, so a begin that fails from here leaves a pointer to its own folder, whose failed.txt fails the end
    if [[ $(basename "$fp_keep") == "$fp_cloud"-footprint-* ]]; then
      mkdir -p "$fp_cache"
      printf '%s\n%s\n' "$fp_keep" "$fp_session" >"$fp_pointer"
    fi
    jq -n --arg cloud "$fp_cloud" --arg context "$fp_context" --arg cluster "$fp_cluster" --arg uid "$uid" --arg kind "$run_kind" \
      --arg commit "$(git -C "$fp_root" rev-parse --short HEAD 2>/dev/null || true)" --argjson started "$(date +%s)" \
      '{cloud: $cloud, run_kind: $kind, cluster: $cluster, cluster_uid: $uid, context: $context, commit: $commit, started: $started}' >"$fp_dir/run.json"
    say "footprint: measuring SetDrift in $fp_namespaces on $fp_context, kept in $fp_keep"
    fp_collect begin
    fp_baseline
    # the sampler runs under footprint.py supervise, which leads a session and process group of its own, so end stops everything under it
    # by that group, even a call whose parent already went and left it to init, which a walk of the process tree no longer finds; and
    # however the sampler itself ends, a KILL too, or a TERM sent to the pid recorded here, the supervisor stops the rest of the group with it
    # the supervisor writes sampler.pid itself before the sampler starts, so a begin stopped right after starting it still leaves the pid for end;
    # with --owner it stops once the run that began it ends; it never gets FOOTPRINT_TRACE, see the header
    rm -f "$fp_dir/sampler.pid"
    env -u FOOTPRINT_TRACE nohup python3 -I -B "$fp_here/footprint.py" supervise --pidfile "$fp_dir/sampler.pid" \
      ${fp_owner:+--owner "$fp_owner" "$fp_dir/sampler-stopped.txt"} "$0" sample --keep "$fp_keep" >/dev/null 2>&1 &
    sampler=$!
    for _ in $(seq 50); do
      [[ ! -s $fp_dir/sampler.pid ]] || break
      sleep 0.1
    done
    if [[ $(cat "$fp_dir/sampler.pid" 2>/dev/null || true) != "$sampler" ]]; then
      echo "the sampler, whose supervisor didn't write its pid" >>"$fp_dir/failed.txt"
      # the pid begin knows, so this begin's cleanup stops whatever of the group did start
      echo "$sampler" >"$fp_dir/sampler.pid"
      touch "$fp_dir/stop"
      fp_exit 1
    fi
    # started once the supervisor leads its own process group and runs footprint.sh sample in it, so end can stop the whole group
    for _ in $(seq 50); do
      [[ $(ps -o pgid= -p "$sampler" 2>/dev/null | tr -d ' ') != "$sampler" || -z $(pgrep -P "$sampler" 2>/dev/null) ]] || break
      sleep 0.1
    done
    if [[ $(ps -o pgid= -p "$sampler" 2>/dev/null | tr -d ' ') != "$sampler" || -z $(pgrep -P "$sampler" 2>/dev/null) ]] || ! fp_sampler_alive "$fp_dir"; then
      echo "the sampler, which didn't start in a process group of its own" >>"$fp_dir/failed.txt"
      touch "$fp_dir/stop"
      fp_exit 1
    fi
    ;;
  secrets)
    [[ -n $fp_context && -n $fp_namespaces ]] || fp_usage
    fp_proxy_up
    for ns in ${fp_namespaces//,/ }; do fp_secrets "$ns"; done
    fp_proxy_down
    ;;
  sample)
    fp_dir=$fp_keep/footprint
    fp_load
    fp_sample
    ;;
  mark)
    [[ -n $fp_keep ]] || { say "footprint: no footprint begun for $fp_cluster, skipping mark $label"; fp_exit 0; }
    fp_pointer_check
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, skipping mark $label"; fp_exit 0; }
    say "footprint: inventory $label"
    fp_collect "$label"
    ;;
  leftovers)
    [[ -n $fp_keep ]] || { say "footprint: no footprint begun for $fp_cluster, skipping the leftovers check"; fp_exit 0; }
    fp_pointer_check
    fp_dir=$fp_keep/footprint
    fp_load || { say "footprint: no footprint begun in $fp_keep, skipping the leftovers check"; fp_exit 0; }
    fp_scope=${fp_scope:-$fp_namespaces}
    n=$(date +%s)
    case $fp_stage in
      namespace)
        say "footprint: looking for anything left in $fp_scope after the uninstall"
        fp_ns_leftovers "leftovers-ns-$n" "$fp_scope"
        ;;
      cluster)
        say "footprint: looking for anything of SetDrift's left on the cluster after uninstalling $fp_scope and deleting its namespaces"
        fp_leftovers "leftovers-$n" "$fp_scope"
        ;;
      *) fp_usage ;;
    esac
    ;;
  installs)
    [[ -n $fp_cloud ]] || fp_usage
    if e2e_installs_setdrift "$fp_cloud"; then echo yes; else echo no; fi
    ;;
  end | check)
    # a session that installs no SetDrift never checks a measurement its pointer names, it's another session's; end cleans it up, since the
    # cluster goes down after it, stopping its sampler and forgetting the pointer, and says so; the folder stays
    if [[ -n $fp_pointed && -n $fp_cloud ]] && ! e2e_installs_setdrift "$fp_cloud"; then
      say "footprint: this session installs no SetDrift, so it doesn't check $fp_keep, session ${fp_pointer_session:-unknown}'s measurement of $fp_cluster"
      if [[ $cmd == end ]]; then
        if [[ -d $fp_keep/footprint ]]; then
          fp_dir=$fp_keep/footprint
          fp_stop_sampler quiet
        fi
        rm -f "$fp_pointer"
        say "footprint: stopped its sampler and forgot the pointer, since the cluster goes down; $fp_keep is kept as it was"
      fi
      fp_exit 0
    fi
    fp_pointer_check
    # from here the folder is this session's own, see fp_cleanup
    fp_end_owns=1
    # a footprint folder whose settings can't be read was begun, so it fails like any measurement that can't be made
    if [[ -n $fp_keep && -d $fp_keep/footprint ]] && ! fp_load_at "$fp_keep"; then
      fp_breach=1
      say "footprint: FAILED: the footprint in $fp_keep has no settings that can be read, so nothing was checked"
      # its sampler, which needs no settings to find, is stopped all the same by fp_cleanup, so nothing of the run outlives its end
      fp_exit 1
    fi
    if [[ -z $fp_keep || ! -d $fp_keep/footprint ]]; then
      where="for ${fp_cluster:-no cluster}"
      [[ -z $fp_keep ]] || where="in $fp_keep"
      # what the session meant to do decides, never a read: a session that installs SetDrift and has no footprint lost its measurement
      if [[ -n $fp_cloud ]] && e2e_installs_setdrift "$fp_cloud"; then
        fp_breach=1
        say "footprint: FAILED: this session installs SetDrift, but no footprint was begun $where, so nothing was measured"
        fp_exit 1
      fi
      say "footprint: no footprint begun $where, nothing to measure"
      fp_exit 0
    fi
    fp_dir=$fp_keep/footprint
    if [[ $cmd == end ]]; then
      # everything end does against the cluster and the registries, its inventory and the image size reads, stops at this deadline
      end_deadline=$(($(date +%s) + ${FOOTPRINT_END_SECONDS:-120}))
      [[ ! -f $fp_pointer ]] || [[ $(sed -n 1p "$fp_pointer") != "$fp_keep" ]] || rm -f "$fp_pointer"
      fp_stop_sampler
      # checking if the API answers, if not the footprint is made from the earlier inventories, so a broken cluster never holds up its teardown
      if fp_timeout 15 kubectl --context "$fp_context" --request-timeout=10s get --raw /readyz >/dev/null 2>&1; then
        # the last cAdvisor read, just before the teardown, so a container that ran since the last sample is read too; with the same retries, and one that still fails fails the check
        # a third of end's time at most, so the end inventory has the rest
        fp_cad_deadline=$(($(date +%s) + (end_deadline - $(date +%s)) / 3))
        fp_cadvisor_read "$(date +%s)" || echo "the final cAdvisor read, which failed or ran past end's deadline, see sampler.log" >>"$fp_dir/failed.txt"
        fp_cad_deadline=""
        fp_end_inventory "$end_deadline"
      else
        say "footprint: the API doesn't answer, measuring from the earlier inventories"
      fi
      rc=0
      FOOTPRINT_DEADLINE=$end_deadline python3 -I -B "$fp_here/footprint.py" aggregate "$fp_dir" "$fp_keep/footprint.json" || rc=$?
      if ((rc != 0)); then
        fp_breach=1
        say "footprint: FAILED: the footprint couldn't be put together from the inventories (status $rc), so it wasn't checked"
        fp_exit 1
      fi
    fi
    rc=0
    python3 -I -B "$fp_here/footprint.py" check "$fp_keep/footprint.json" "$budget" "$(dirname "$fp_keep")" "$fp_keep/report.md" "$fp_keep/footprint-diff.json" || rc=$?
    case $rc in
      0) say "footprint: within budget, footprint.json in $fp_keep" ;;
      3) fp_breach=1; say "footprint: OVER BUDGET, see $fp_keep/report.md"; fp_exit 1 ;;
      4) fp_breach=1; say "footprint: the budget file $budget can't be used, see above"; fp_exit 1 ;;
      *) fp_breach=1; say "footprint: FAILED: the budget check stopped with an error (status $rc), so the footprint wasn't checked"; fp_exit 1 ;;
    esac
    fp_exit 0
    ;;
  *) fp_usage ;;
esac
e2e_done=1

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
