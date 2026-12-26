#!/usr/bin/env bash
# Rebuilds the test corpus cache from sources.tsv, every source at its pinned commit or chart version.
# Usage: test/corpus/fetch.sh [set-name ...]   (default: every set; FORCE=1 rebuilds sets already built)
# Needs git, helm, kubectl (for kustomize), and for the bulk sample python3 with pyarrow.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
corpus=${SETDRIFT_CORPUS:-$HOME/.cache/setdrift-corpus}
src=$corpus/src
sets=$corpus/sets
mkdir -p "$src" "$sets"
only=" $* "

# clone gives back a checkout of repo at commit, cached under src/, with only the paths asked for checked out
clone() {
  local url=$1 ref=$2 dir p
  shift 2
  dir=$src/$(basename "$url" .git)-${ref:0:12}
  if [ ! -d "$dir/.git" ]; then
    git init -q "$dir"
    git -C "$dir" remote add origin "$url"
    git -C "$dir" sparse-checkout set --no-cone /LICENSE
    git -C "$dir" fetch -q --depth 1 --filter=blob:none origin "$ref"
    git -C "$dir" checkout -q FETCH_HEAD
  fi
  for p in "$@"; do
    # checking if its the whole repo, which sparse-checkout writes as /*
    if [ "$p" = . ]; then git -C "$dir" sparse-checkout disable; else git -C "$dir" sparse-checkout add "/$p"; fi
  done
  echo "$dir"
}

# copy_manifests copies the yaml and json files at path (a file or a directory) into out, keeping the tree
copy_manifests() {
  local from=$1 out=$2
  if [ -f "$from" ]; then cp "$from" "$out/"; return; fi
  (cd "$from" && find . -type f \( -name '*.yaml' -o -name '*.yml' -o -name '*.json' \) -not -path '*/.*/*') |
    while read -r f; do mkdir -p "$out/$(dirname "$f")"; cp "$from/$f" "$out/$f"; done
}

# split copies each fixture file to its own flat name, leaving out the test tools' own files
split_fixtures() {
  local from=$1 out=$2
  # fixtures often sit in dot-directories like .chainsaw-test, so only .git and .github are left out
  (cd "$from" && find . -type f \( -name '*.yaml' -o -name '*.yml' \) -not -path '*/.git/*' -not -path '*/.github/*' \
     -not -name 'chainsaw-test.yaml' -not -name 'kyverno-test.yaml' -not -name 'artifacthub-pkg.yml' \
     -not -name 'Chart.yaml' -not -name 'values*.yaml' -not -name '*config*.yaml' -not -path '*/workflows/*') |
    sort | while read -r f; do cp "$from/$f" "$out/$(echo "${f#./}" | tr '/' '_')"; done
}

# helm_args turns the args column into helm flags; values=@file is a file in the chart, values=file one in test/corpus
helm_args() {
  local args=$1 chart=$2 a
  [ -n "$args" ] || return 0
  IFS=';' read -ra parts <<< "$args"
  for a in "${parts[@]}"; do
    case $a in
      values=@*) echo "-f"; echo "$chart/${a#values=@}" ;;
      values=*) echo "-f"; echo "$here/${a#values=}" ;;
      set=*) echo "--set"; echo "${a#set=}" ;;
    esac
  done
}

# tf_render renders a terraform templatefile the way the module would with every flag off, %{ if } branches dropped and %{ else } branches kept
tf_render() {
  awk '
    /^ *%\{ *if / { depth++; keep[depth]=0; next }
    /^ *%\{ *else *\}/ { keep[depth]=1; next }
    /^ *%\{ *endif *\}/ { depth--; next }
    { ok=1; for (i=1;i<=depth;i++) if (!keep[i]) ok=0; if (ok) print }
  ' "$1" | sed -E \
    -e 's#\$\{image_repository\}#public.ecr.aws/aws-containers/retail-store-sample#' \
    -e 's#\$\{image_tag\}#1.6.3#' \
    -e 's#\$\{(role_arn|adot_xray_role_arn)\}#arn:aws:iam::111111111111:role/retail-store#' \
    -e 's#\$\{security_group_id\}#sg-00000000000000000#' \
    -e 's#\$\{search_enabled\}#false#' \
    -e 's#\$\{[a-z_]*password\}#placeholder-not-a-secret#' \
    -e 's#\$\{[a-z_]*port\}#5432#' \
    -e 's#\$\{[a-z_]*\}#retail-store-example#'
}

{
  echo "# SetDrift test corpus sources"
  echo
  echo "Built by setdrift-engine test/corpus/fetch.sh from sources.tsv on $(date -u +%Y-%m-%d). Each set names the repo, commit or chart version, and path it came from."
  echo
  echo "| Set | Source | Commit or version | Path | License |"
  echo "|---|---|---|---|---|"
} > "$corpus/SOURCES.md.new"

while IFS=$'\t' read -r set method source ref path license tags args; do
  case $set in ''|'#'*) continue ;; esac
  echo "| $set | $source | $ref | $path | $license |" >> "$corpus/SOURCES.md.new"
  if [ "$only" != "  " ] && [[ $only != *" $set "* ]]; then continue; fi
  out=$sets/$set
  # checking if the set is built already, if so its kept unless FORCE=1
  if [ -z "${FORCE:-}" ] && { [ -n "$(ls -A "$out" 2>/dev/null)" ] || [ -d "$out-01" ]; }; then continue; fi
  rm -rf "$out"; mkdir -p "$out"
  echo "building $set ($method)" >&2
  # a set that fails to build is removed, so the next run builds it again
  trap 'rm -rf "$out"' EXIT
  case $method in
    files|split|kustomize|helm-dir|tf-helm)
      # a kustomize overlay reads its bases beside it and a chart its file:// dependencies, so the whole top directory is checked out
      want=$path
      case $method in kustomize|helm-dir) want=${path%%/*}/ ;; esac
      if [ "$method" = tf-helm ]; then repo=$(clone "$source" "$ref" "$path" src/); else repo=$(clone "$source" "$ref" "$want"); fi
      ;;
  esac
  case $method in
    files) copy_manifests "$repo/$path" "$out" ;;
    split) split_fixtures "$repo/$path" "$out" ;;
    kustomize) kubectl kustomize "$repo/$path" > "$out/manifests.yaml" ;;
    helm-dir)
      helm dependency build "$repo/$path" >/dev/null 2>&1 || true
      flags=(); while IFS= read -r l; do flags+=("$l"); done < <(helm_args "$args" "$repo/$path")
      helm template "$set" "$repo/$path" -n "$set" --include-crds ${flags[@]+"${flags[@]}"} > "$out/manifests.yaml" ;;
    helm-repo)
      flags=(); while IFS= read -r l; do flags+=("$l"); done < <(helm_args "$args" "")
      if [[ $source == oci://* ]]; then chart=(--version "$ref" "$source/$path"); else chart=(--repo "$source" --version "$ref" "$path"); fi
      # a chart repository can time out, so the render is tried three times
      for try in 1 2 3; do
        helm template "$path" "${chart[@]}" -n "$path" --include-crds ${flags[@]+"${flags[@]}"} > "$out/manifests.yaml" && break
        [ "$try" = 3 ] && { rm -rf "$out"; exit 1; }
        sleep 5
      done ;;
    tf-helm)
      # each values file is the chart of the same name, as terraform/eks/default/kubernetes.tf installs them
      for v in "$repo/$path"/*.yaml; do
        n=$(basename "$v" .yaml); c=$n; [ "$n" = carts ] && c=cart
        [ -d "$repo/src/$c/chart" ] || continue
        tf_render "$v" > "$out/.values-$n.yaml"
        helm template "$n" "$repo/src/$c/chart" -n "$n" -f "$out/.values-$n.yaml" > "$out/$n.yaml"
        rm "$out/.values-$n.yaml"
      done ;;
    hf)
      pq=$src/the-stack-yaml-k8s/parquet; mkdir -p "$pq"
      IFS=',' read -ra shards <<< "$path"
      for s in "${shards[@]}"; do
        f=$pq/$(basename "$s"); [ -s "$f" ] || curl -fsSL -o "$f" "$source/resolve/$(echo "$ref" | sed 's#/#%2F#g')/$s"
      done
      rm -rf "$out" "$sets/$set"-*
      "${PYTHON:-python3}" -I "$here/hf_sample.py" "$pq" "$sets" "bulk-the-stack" "$args" ;;
    *) echo "unknown method $method for $set" >&2; exit 1 ;;
  esac
  trap - EXIT
done < "$here/sources.tsv"
mv "$corpus/SOURCES.md.new" "$corpus/SOURCES.md"

# writes sets.yaml, with each set's files, kinds, size and tags
(cd "$here/../.." && go run ./test/corpus/cmd/corpus index --corpus "$corpus" --sources "$here/sources.tsv")

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
