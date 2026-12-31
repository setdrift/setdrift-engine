#!/usr/bin/env bash
# the fixture agent's log and the check that its newest snapshot was sent, which the findings checks wait on, a part of e2e-lib.sh, which sources every part in order, never source it on its own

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

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
