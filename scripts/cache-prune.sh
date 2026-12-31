#!/usr/bin/env bash
# cache-prune.sh ref <ref>... | prune | plan
#
# keeps the actions cache under github's 10 GB, so github never has to evict
# main's warm go caches. needs GH_TOKEN with actions: write and GH_REPO.
#   ref    deletes every cache a ref saved (a closed pull request's)
#   prune  deletes, in order:
#          1. superseded: an older entry of the same key family on the same
#             ref (go-test-<go.sum> on main is replaced when go.sum changes), if
#             over SUPERSEDE_MIN_MB (default 100). smaller ones, like a tools
#             cache an older pull request still restores by exact key, wait
#             for the stale rule
#          2. stale: not used for MAX_IDLE_DAYS (default 3)
#          3. over MAX_GB (default 6): the least recently used, until under
#          the newest entry of each key family on main is never deleted
#   plan   reads the cache list as json on stdin and prints what prune would
#          delete, one tab-separated line per entry; nothing is deleted
# DRY_RUN=1 (or true) prints what prune or ref would delete and deletes nothing
# a failed delete fails the run, except a 404 for an entry already gone
# scripts/cache-prune-test.sh tests it
#
# a key family is the key up to its first hash: go-test, go-release, tools,
# setup-go-Linux-x64-ubuntu26-go-1.27.5. a key with no hash (buildkit-blob-1-sha256:x)
# is its own family, kept only while used

set -euo pipefail

mode=${1:?usage: cache-prune.sh ref <ref>... | prune | plan}
shift
max_idle_days=${MAX_IDLE_DAYS:-3}
max_gb=${MAX_GB:-6}
supersede_min_mb=${SUPERSEDE_MIN_MB:-100}
case ${DRY_RUN:-} in
1 | true) dry_run=true ;;
"" | 0 | false) dry_run=false ;;
*) echo "DRY_RUN is 1, true, 0, false or unset, not $DRY_RUN" >&2; exit 2 ;;
esac

# prints id, ref, size in MB, last used and key of each entry to delete
plan() {
	jq -r --argjson idle "$max_idle_days" --argjson maxgb "$max_gb" --argjson minmb "$supersede_min_mb" '
		def family: (.key | split("-")) as $p
			| ([range(0; $p | length) | select($p[.] | test("^[0-9a-f]{8,}(#[0-9]+)?$"))] | first) as $at
			| if $at == null then null else $p[0:$at] | join("-") end;
		def used: .last_accessed_at | sub("\\.[0-9]+"; "") | fromdateiso8601;
		(now - $idle * 86400) as $cutoff
		| ($maxgb * 1e9) as $cap
		| map(. + {family: family})
		# the newest of each family on its ref; on main it is never deleted
		| (map(select(.family != null)) | group_by([.ref, .family]) | map(max_by(.created_at) | .id)) as $newest
		| map(. + {keep: (.ref == "refs/heads/main" and (.id as $i | $newest | index($i)) != null)})
		| map(. + {why: (
			if .keep then null
			elif .family != null and .size_in_bytes > $minmb * 1e6 and ((.id as $i | $newest | index($i)) == null) then "superseded"
			elif used < $cutoff then "stale"
			else null end)})
		# then the least recently used of the rest, until the total is under the cap
		| (map(select(.why == null) | .size_in_bytes) | add // 0) as $left
		| (map(select(.why == null and (.keep | not))) | sort_by(.last_accessed_at)) as $lru
		| (reduce $lru[] as $c ({left: $left, ids: []};
			if .left > $cap then {left: (.left - $c.size_in_bytes), ids: (.ids + [$c.id])} else . end)) as $over
		| map(if .why == null and ((.id as $i | $over.ids | index($i)) != null) then .why = "over \($maxgb) GB" else . end)
		| .[] | select(.why != null)
		| [.id, .why, .ref, (.size_in_bytes / 1e6 | floor | tostring) + " MB", .last_accessed_at, .key] | @tsv'
}

list() {
	gh api --paginate --slurp "repos/$GH_REPO/actions/caches?per_page=100" | jq '[.[].actions_caches[]]'
}

total() {
	jq -r '"\(length) entries, \((map(.size_in_bytes) | add // 0) / 1e9 * 100 | floor / 100) GB"'
}

delete() {
	local id rest err failed=0
	while IFS=$'\t' read -r id rest; do
		[ -n "$id" ] || continue
		printf 'delete %s\t%s\n' "$id" "$rest"
		[ "$dry_run" = true ] && continue
		# already gone (another run, or github's own eviction) is fine, any other failure fails the run
		if ! err=$(gh api -X DELETE "repos/$GH_REPO/actions/caches/$id" --silent 2>&1); then
			case $err in
			*"HTTP 404"*) echo "  $id was already gone" ;;
			*) echo "  $id: $err" >&2; failed=1 ;;
			esac
		fi
	done
	return "$failed"
}

case $mode in
plan)
	plan
	;;
prune)
	caches=$(list)
	echo "before: $(total <<<"$caches")"
	plan <<<"$caches" | delete
	[ "$dry_run" = true ] || echo "after: $(list | total)"
	;;
ref)
	[ $# -gt 0 ] || { echo "usage: cache-prune.sh ref <ref>..." >&2; exit 2; }
	caches=$(list)
	# every ref is tried, so a failed delete on the first doesn't skip the rest
	failed=0
	for ref in "$@"; do
		jq -r --arg ref "$ref" '.[] | select(.ref == $ref)
			| [.id, "closed", .ref, (.size_in_bytes / 1e6 | floor | tostring) + " MB", .last_accessed_at, .key] | @tsv' <<<"$caches" | delete || failed=1
	done
	exit "$failed"
	;;
*)
	echo "usage: cache-prune.sh ref <ref>... | prune | plan" >&2
	exit 2
	;;
esac

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
