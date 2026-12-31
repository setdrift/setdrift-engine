// checks the parts of lib/capture.sh and lib/kube.sh that decide what a failed run keeps and what counts as applied, with stand-in kubectl, without a cluster

package groundtruth_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// captureLib is the start of a body that sources lib/capture.sh, with a stand-in redactor that copies what it is sent, so a test reads what the
// capture would keep
func captureLib(t *testing.T) string {
	t.Helper()
	lib, err := filepath.Abs("lib/capture.sh")
	if err != nil {
		t.Fatal(err)
	}
	return `source ` + lib + `
gt_redact=$gt_work/copy-redact
printf '#!/bin/bash\ncase $1 in send) cat >"$3" ;; *) cat >/dev/null ;; esac\n' >"$gt_redact"
chmod +x "$gt_redact"
gt_cap_sock=stand-in
gt_cap_begin 60
`
}

// check that api-resources failing on one stale group still captures the namespace's objects of every kind it listed, and records the failure
func TestCaptureKeepsTheServedKinds(t *testing.T) {
	body := captureLib(t) + `kubectl() {
  echo "kubectl $*" >>"$FAKE_LOG"
  case "$*" in
    *api-resources*) printf 'configmaps\nsecrets\nservices\nevents\n'; echo 'error: unable to retrieve the complete list of server APIs: metrics.k8s.io/v1beta1: the server is currently unable to handle the request' >&2; return 1 ;;
    *"get secrets"*) echo '{"items":[]}' ;;
    *"get pods"*) echo '' ;;
  esac
  return 0
}
gt_cap_ns aws kc sd-gt-abcd1234-lb-x ns
cat "$(gt_cap_dir)/items.jsonl"`
	out, _, log := runLib(t, body)
	if !strings.Contains(log, "get configmaps,services -o json") {
		t.Errorf("the served kinds werent read:\n%s", log)
	}
	if !strings.Contains(out, `"path":"ns/api-resources.stderr","status":"failed"`) || !strings.Contains(out, "metrics.k8s.io") {
		t.Errorf("the failed api-resources isnt recorded:\n%s", out)
	}
	if strings.Contains(out, "couldnt list the cluster's namespaced kinds") {
		t.Errorf("a partial list was read as none:\n%s", out)
	}
}

// check that previous logs are read only for a container that restarted, and the others say why theyre not read
func TestPreviousLogsOnlyAfterARestart(t *testing.T) {
	body := captureLib(t) + `kubectl() {
  echo "kubectl $*" >>"$FAKE_LOG"
  case "$*" in
    *api-resources*) echo configmaps ;;
    *"get secrets"*) echo '{"items":[]}' ;;
    *"get pods -o jsonpath"*) echo shop lost ;;
    *"get pod shop -o json"*) echo '{"spec":{"initContainers":[{"name":"init"}],"containers":[{"name":"web"},{"name":"side"}]},"status":{"initContainerStatuses":[{"name":"init","restartCount":0}],"containerStatuses":[{"name":"web","restartCount":2},{"name":"side","restartCount":0}]}}' ;;
    *"get pod lost -o json"*) echo '{"spec":{"containers":[{"name":"app"}]}}' ;;
  esac
  return 0
}
gt_cap_ns aws kc sd-gt-abcd1234-lb-x ns
cat "$(gt_cap_dir)/items.jsonl"`
	out, _, log := runLib(t, body)
	if !strings.Contains(log, "logs shop -c web --previous") || strings.Contains(log, "-c side --previous") || strings.Contains(log, "-c init --previous") {
		t.Errorf("want previous logs of web alone:\n%s", log)
	}
	// a Pod that doesnt say its restart count has its previous logs read, unknown is never taken for none
	if !strings.Contains(log, "logs lost -c app --previous") {
		t.Errorf("want previous logs read when the count is unknown:\n%s", log)
	}
	for _, c := range []string{"init", "web", "side"} {
		if !strings.Contains(log, "logs shop -c "+c+" --tail") {
			t.Errorf("the logs of %s werent read:\n%s", c, log)
		}
	}
	if !strings.Contains(out, `"path":"ns/logs/shop.side.previous.log","status":"ok","why":"not read, the container never restarted`) {
		t.Errorf("want the skipped previous logs noted:\n%s", out)
	}
}

// check that a case stopped before it was judged, as gt_lanes_stop leaves one, is captured in the run's capture, one stopped mid-capture too,
// a judged one isnt again,
// and one past the capture's deadline is recorded as not read
func TestStoppedCasesAreCaptured(t *testing.T) {
	body := captureLib(t) + `gt_capture_case() { echo "CAPTURED $1 $2 $3"; }
for c in lb/stopped lb/judged lb/never lb/early lb/late lb/partial; do mkdir -p "$gt_work/cases/${c/\//-}"; echo "{\"case\":\"$c\"}" >>"$gt_work/plan.jsonl"; done
printf '1\tstart\t0\n' >"$gt_work/cases/lb-stopped/steps.tsv"
printf '1\tstart\t0\n2\tjudged\t1\n' >"$gt_work/cases/lb-judged/steps.tsv"
echo "aws kc sd-gt-abcd1234-lb-early" >"$gt_work/cases/lb-early/namespaces"
printf '1\tstart\t0\n2\tbody\t1\n' >"$gt_work/cases/lb-partial/steps.tsv"
mkdir -p "$(gt_cap_dir)/cases/lb-partial"
gt_capture_stopped
echo "END $gt_cap_end_at"
gt_cap_end_at=1
printf '1\tstart\t0\n' >"$gt_work/cases/lb-late/steps.tsv"
gt_capture_stopped
cat "$(gt_cap_dir)/items.jsonl"`
	out, _, _ := runLib(t, body)
	if !strings.Contains(out, "CAPTURED lb/stopped ") || !strings.Contains(out, "CAPTURED lb/early ") || strings.Contains(out, "CAPTURED lb/judged") || strings.Contains(out, "CAPTURED lb/never") ||
		!strings.Contains(out, "CAPTURED lb/partial ") {
		t.Errorf("want the stopped cases captured alone, one with namespaces and no steps too:\n%s", out)
	}
	if strings.Contains(out, "CAPTURED lb/late") || !strings.Contains(out, `"path":"cases/lb-late/steps.tsv","status":"missing"`) {
		t.Errorf("want the late case recorded as not read:\n%s", out)
	}
	if !strings.Contains(out, `"path":"cases/lb-stopped/steps.tsv","status":"failed","why":"the case was stopped before it was judged`) {
		t.Errorf("the stopped case isnt recorded:\n%s", out)
	}
}

// check that no raw read is ever on disk: a folder watcher polls the run folder all through reads stopped by TERM, by SIGKILL of the capture,
// by SIGKILL of the redactor, and by SIGKILL of the whole shell that started the redactor, as a run.sh killed would be, and no file it sees,
// capture-raw/ and any .raw or raw. file included, ever holds the reads' marker, a read that finished is written redacted, a planted value
// hidden, the redactor ends once the shell that started it is killed, and judged comes only after a failed case's capture, in run.sh
func TestCaptureLeavesNoRawRead(t *testing.T) {
	if _, err := exec.LookPath("pkill"); err != nil {
		t.Skip("no pkill")
	}
	bin := filepath.Join(t.TempDir(), "capture-redact")
	if out, err := exec.Command("go", "build", "-o", bin, "../capture-redact").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	lib, err := filepath.Abs("lib/capture.sh")
	if err != nil {
		t.Fatal(err)
	}
	sock, err := os.MkdirTemp("/tmp", "gtr-test.")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sock)
	// start is a shell that starts the redactor, as run.sh does, with a planted value on descriptor 3, and reads in the capture
	start := `source ` + lib + `
gt_redact=` + bin + `
gt_cap_begin 60
if [[ $(type -t gt_cap_serve) == function ]]; then GT_KNOWN_FD=3 gt_cap_serve "$1" 3< <(printf %s plantedQ7v9Lm2xZp4w | base64); fi
`
	body := `watch() { while :; do
    find "$gt_work" \( -name capture-raw -o -name '*.raw' -o -name 'raw.*' \) -print 2>/dev/null
    grep -rlF rawreadX9q "$gt_work" 2>/dev/null
    sleep 0.02
  done >>"$TMPDIR_T/seen" 2>/dev/null; }
TMPDIR_T=$(mktemp -d)
watch &
w=$!
slow() { echo "greeting rawreadX9q $1"; sleep 6; }
server() { pgrep -f "capture-redact serve.*` + sock + `/s.sock" | head -1; }
cat >"$TMPDIR_T/start.sh" <<'EOS'
` + start + `EOS
source "$TMPDIR_T/start.sh" ` + sock + `/s.sock
sleep 0.5
set -m
( gt_cap_cmd logs logs/term.log slow term ) &
p=$!
sleep 1
kill -TERM -- -"$p"
wait "$p"
( gt_cap_cmd logs logs/kill.log slow kill ) &
p=$!
sleep 1
kill -KILL -- -"$p"
wait "$p"
set +m
gt_cap_cmd logs logs/done.log printf 'finished read plantedQ7v9Lm2xZp4w\n' || true
echo "DONE: $(cat "$gt_work/capture/logs/done.log" 2>/dev/null)"
# the redactor killed mid-read
( gt_cap_cmd logs logs/server.log slow server ) &
p=$!
sleep 1
s=$(server)
[[ -z $s ]] || kill -KILL "$s"
wait "$p"
# the whole shell that started the redactor killed, as a run.sh killed would be
export gt_work
set -m
bash -c 'source "$1/start.sh" "$2"; sleep 0.5; gt_cap_cmd logs logs/shell.log slow shell' _ "$TMPDIR_T" ` + sock + `/s2.sock &
p=$!
sleep 2
kill -KILL -- -"$p"
wait "$p" 2>/dev/null
set +m
for i in 1 2 3 4 5 6 7 8 9 10; do pgrep -f "capture-redact serve.*` + sock + `/s2.sock" >/dev/null || break; sleep 0.5; done
echo "LEFT: $(pgrep -f "capture-redact serve.*` + sock + `/s2.sock" | wc -l | tr -d ' ')"
sleep 0.3
kill "$w"
echo "SEEN: $(sort -u "$TMPDIR_T/seen" | tr '\n' ' ')"
echo "RAW: $(find "$gt_work" \( -name capture-raw -o -name '*.raw' -o -name 'raw.*' \) | wc -l | tr -d ' ') $(grep -rlF rawreadX9q "$gt_work" | wc -l | tr -d ' ')"`
	out, _, _ := runLib(t, body)
	for _, want := range []string{"DONE: finished read SETDRIFT_REDACTED", "LEFT: 0", "SEEN: \n", "RAW: 0 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q:\n%s", want, out)
		}
	}
	run, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	r := string(run)
	if c, j := strings.Index(r, `gt_capture_case "$id" "$dir" ||`), strings.Index(r, `gt_mark "$dir" judged`); c < 0 || j < c {
		t.Error("run.sh marks a case judged before its capture")
	}
}

// check gt_ns_delete retries a transient error, like a TLS handshake timeout, so one blip of the API server never leaves a namespace behind
func TestNamespaceDeleteRetries(t *testing.T) {
	body := `kubectl() {
  if [[ "$*" == *"get configmap"* && ! -f $gt_work/blipped ]]; then
    : >"$gt_work/blipped"
    echo "BLIP" >>"$FAKE_LOG"
    echo "Unable to connect to the server: net/http: TLS handshake timeout" >&2
    return 1
  fi
  command kubectl "$@"
}
gt_ns_delete kc sd-gt-abcd1234-lb-x && echo DELETED || echo FAILED`
	out, _, log := runLib(t, body, "E2E_RETRY_SECONDS=5")
	if !strings.Contains(out, "DELETED") || !strings.Contains(log, "BLIP\nkubectl --kubeconfig kc --request-timeout=60s -n sd-gt-abcd1234-lb-x get configmap") || !strings.Contains(log, "delete ns sd-gt-abcd1234-lb-x") {
		t.Errorf("want the delete retried past one blip:\n%s\n%s", out, log)
	}
}

// check that a source whose apply failed is never applied on a target nor probed there, the target's fact saying why, and is still translated
func TestFailedSourceStopsTheTargets(t *testing.T) {
	run, err := filepath.Abs("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	body := `eval "$(sed -n '/^gt_case_body() {/,/^}/p;/^gt_error_fact() {/,/^}/p;/^gt_upper() /p;/^gt_target_cloud() /p;/^gt_target_cluster() /p;/^gt_export_scope() {/,/^}/p' ` + run + `)"
gt_kubeconfig() { echo "kc-$1"; }
gt_apply() { echo "the source didnt apply"; return 1; }
gt_probe() { echo "PROBED $9" >>"$gt_work/calls"; }
gt_translate() { echo "TRANSLATED" >>"$gt_work/calls"; echo "$gt_work/tdir"; }
gt_apply_overlay() { echo "TARGET-APPLIED" >>"$gt_work/calls"; }
gt_mark() { :; }
setdrift=true here=$gt_work cases=$gt_work
gt=gt_stub
gt_stub() { :; }
dir=$gt_work/case
mkdir -p "$dir"
gt_case_body '{"case":"lb/shop","cloud":"aws","cluster":"fixture","namespace":"sd-gt-abcd1234-lb","manifest":"/m.yaml","object":"Service/shop","probe":"lb-scheme","targetProbe":"lb-scheme","deadlineSeconds":1,"targetDeadlineSeconds":1,"runs":[{"case":"lb/shop","target":"aks","namespace":"sd-gt-abcd1234-lb-aks"}]}' "$dir"
cat "$gt_work/calls"
cat "$dir"/target-*.json
cat "$dir/source.json"`
	out, _, _ := runLib(t, body)
	if strings.Contains(out, "TARGET-APPLIED") || strings.Contains(out, "PROBED") {
		t.Errorf("a failed source was applied or probed on a target:\n%s", out)
	}
	if !strings.Contains(out, "TRANSLATED") || !strings.Contains(out, "translated but not applied, the source failed") || !strings.Contains(out, "applying the source manifest failed") {
		t.Errorf("want the run translated and both facts saying why:\n%s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
