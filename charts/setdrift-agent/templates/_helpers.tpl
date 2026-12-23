{{/* the name every object of the release takes */}}
{{- define "setdrift-agent.name" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* the labels every object carries */}}
{{- define "setdrift-agent.labels" -}}
app.kubernetes.io/name: setdrift-agent
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{/* the topology value, checked, single when unset, as after helm upgrade --reuse-values from a chart without it */}}
{{- define "setdrift-agent.topology" -}}
{{- $t := .Values.topology | default "single" }}
{{- if not (has $t (list "single" "split")) }}
{{- fail "topology must be single or split" }}
{{- end }}
{{- if eq $t "split" }}
{{- if not (dig "preview" false (.Values.gatekeeper | default dict)) }}
{{- fail "topology split: the gatekeeper isn't released yet" }}
{{- end }}
{{- if ne .Values.destination.type "ingest" }}
{{- fail "topology split needs destination.type ingest: the gatekeeper forwards to SetDrift ingest only" }}
{{- end }}
{{- if not (dig "enabled" false (.Values.networkPolicy | default dict)) }}
{{- fail "topology split needs networkPolicy.enabled: the collector stops when its NetworkPolicy isn't enforced" }}
{{- end }}
{{- end }}
{{- $t -}}
{{- end -}}

{{/* the gatekeeper's name, its Deployment, Service and NetworkPolicy take it */}}
{{- define "setdrift-agent.gatekeeper" -}}
{{- printf "%s-gatekeeper" (.Release.Name | trunc 52 | trimSuffix "-") -}}
{{- end -}}

{{/* the labels the gatekeeper's Deployment selects its pod by, another name than the agent's so neither selector or policy matches the other's pod */}}
{{- define "setdrift-agent.gatekeeperSelector" -}}
app.kubernetes.io/name: setdrift-gatekeeper
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* the labels the Deployment selects its pod by */}}
{{- define "setdrift-agent.selector" -}}
app.kubernetes.io/name: setdrift-agent
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* the API groups other than the core one the agent reads, as a JSON list: the built-in groups, every CRD's group and rbac.extraApiGroups */}}
{{- define "setdrift-agent.apiGroups" -}}
{{- /* coordination.k8s.io (leases) and events.k8s.io hold only runtime state the collector skips, so theyre not read */}}
{{- $groups := list "admissionregistration.k8s.io" "apiextensions.k8s.io" "apiregistration.k8s.io" "apps" "autoscaling" "batch"
  "certificates.k8s.io" "discovery.k8s.io" "flowcontrol.apiserver.k8s.io"
  "internal.apiserver.k8s.io" "networking.k8s.io" "node.k8s.io" "policy" "rbac.authorization.k8s.io" "resource.k8s.io"
  "scheduling.k8s.io" "storage.k8s.io" "storagemigration.k8s.io" -}}
{{- /* read with defaults, so an upgrade with --reuse-values from a chart without rbac still renders */}}
{{- $rbac := .Values.rbac | default dict }}
{{- range (dig "extraApiGroups" list $rbac) }}
{{- if or (eq . "") (eq . "*") }}
{{- fail "rbac.extraApiGroups can't hold \"\" or \"*\", either would reach pod and node subresources like nodes/proxy" }}
{{- end }}
{{- $groups = append $groups . }}
{{- end }}
{{- if (dig "customResourceGroups" true $rbac) }}
{{- /* without a cluster to look CRDs up in, as under Argo CD or helm template, lookup gives nothing, so the common groups stand in */}}
{{- if (include "setdrift-agent.rendered" .) }}
{{- /* and the render fails unless the CRD groups are named, so a role that can't read the cluster's custom resources is never quiet */}}
{{- if not (or (dig "extraApiGroups" list $rbac) (dig "renderedGroupsOnly" false $rbac)) }}
{{- fail `rendered without a cluster (Argo CD, helm template, a client dry run), so the chart can't look up your CRDs and the agent would read only the common groups in rbac.renderedGroups. List your CRDs' groups in rbac.extraApiGroups, from kubectl get crd -o jsonpath='{.items[*].spec.group}', or set rbac.renderedGroupsOnly=true to read only rbac.renderedGroups, or rbac.customResourceGroups=false to read no custom resources` }}
{{- end }}
{{- range (dig "renderedGroups" list $rbac) }}
{{- $groups = append $groups . }}
{{- end }}
{{- else }}
{{- $crds := lookup "apiextensions.k8s.io/v1" "CustomResourceDefinition" "" "" }}
{{- range (dig "items" list $crds) }}
{{- $groups = append $groups .spec.group }}
{{- end }}
{{- end }}
{{- end }}
{{- $groups | uniq | sortAlpha | toJson }}
{{- end -}}

{{/* "true" when the chart is rendered without a cluster, so lookup gives nothing: the kube-system namespace is always there in a cluster */}}
{{- define "setdrift-agent.rendered" -}}
{{- if not (lookup "v1" "Namespace" "" "kube-system") }}true{{ end -}}
{{- end -}}

{{/* the bytes in a quantity like 200Mi, 1Gi or 500M, for comparing sizes */}}
{{- define "setdrift-agent.bytes" -}}
{{- $q := toString . }}
{{- $units := dict "" 1 "Ki" 1024 "Mi" 1048576 "Gi" 1073741824 "Ti" 1099511627776 "k" 1000 "M" 1000000 "G" 1000000000 "T" 1000000000000 }}
{{- $unit := regexReplaceAll "^[0-9]+" $q "" }}
{{- if not (hasKey $units $unit) }}
{{- fail (printf "%s is not a size like 200Mi or 1Gi" $q) }}
{{- end }}
{{- mul (regexFind "^[0-9]+" $q | int64) (get $units $unit) }}
{{- end -}}
