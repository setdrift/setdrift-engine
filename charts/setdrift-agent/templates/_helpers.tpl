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
{{- if ne .Values.destination.type "ingest" }}
{{- fail "topology split needs destination.type ingest: the gatekeeper forwards to SetDrift ingest only" }}
{{- end }}
{{- if not (dig "enabled" false (.Values.networkPolicy | default dict)) }}
{{- fail "topology split needs networkPolicy.enabled: the collector stops when its NetworkPolicy isn't enforced" }}
{{- end }}
{{- end }}
{{- $t -}}
{{- end -}}

{{/* "true" when the buffer and the state file are on the claim: buffer.persistence.enabled when it's set, otherwise on with ingest,
where a new pod without the enrolled key needs a new enrollment token, and off with s3 or dir, so a cluster without a default StorageClass still schedules the pod */}}
{{- define "setdrift-agent.persistence" -}}
{{- $p := dig "persistence" dict (.Values.buffer | default dict) | default dict }}
{{- $e := dig "enabled" nil $p }}
{{- if kindIs "bool" $e }}
{{- if $e }}true{{ end }}
{{- else if has $e (list "true" "false") }}
{{- if eq $e "true" }}true{{ end }}
{{- else if or (kindIs "invalid" $e) (eq (toString $e) "") }}
{{- if eq .Values.destination.type "ingest" }}true{{ end }}
{{- else }}
{{- fail "buffer.persistence.enabled must be true, false or empty" }}
{{- end }}
{{- end -}}

{{/* the claim's size: buffer.persistence.size when it's set; otherwise the size of the claim the release already has,
so an upgrade never resizes it, which a StorageClass without volume expansion refuses; either must be more than buffer.maxSize, checked by the same comparison;
otherwise the buffer's volume size, buffer.maxSize, a quarter more and 64Mi, in Mi rounded up */}}
{{- define "setdrift-agent.persistenceSize" -}}
{{- $maxSize := include "setdrift-agent.bytes" .Values.buffer.maxSize | int64 }}
{{- $size := dig "persistence" "size" "" (.Values.buffer | default dict) | default "" | toString }}
{{- $tooSmall := "buffer.persistence.size must be more than buffer.maxSize" }}
{{- if not $size }}
{{- $claim := lookup "v1" "PersistentVolumeClaim" .Release.Namespace (printf "%s-buffer" (include "setdrift-agent.name" .)) | default dict }}
{{- $size = dig "spec" "resources" "requests" "storage" "" $claim | toString }}
{{- $tooSmall = printf "the existing claim %s-buffer (%s) is no bigger than buffer.maxSize (%s); set buffer.persistence.size to more than buffer.maxSize, on a StorageClass that allows volume expansion" (include "setdrift-agent.name" .) $size (toString .Values.buffer.maxSize) }}
{{- end }}
{{- if $size }}
{{- if le (include "setdrift-agent.bytes" $size | int64) $maxSize }}
{{- fail $tooSmall }}
{{- end }}
{{- $size }}
{{- else }}
{{- $volumeSize := add $maxSize (div $maxSize 4) 67108864 }}
{{- printf "%dMi" (div (add $volumeSize 1048575) 1048576) }}
{{- end }}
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
{{- /* never granted: aks.clusterconfig.azure.com and clusterconfig.azure.com hold the protected settings and Git credentials Azure sends AKS and Arc clusters
(https://learn.microsoft.com/en-us/azure/azure-arc/kubernetes/conceptual-data-exchange), and tap.linkerd.io streams live traffic, which isnt configuration */}}
{{- $never := list "aks.clusterconfig.azure.com" "clusterconfig.azure.com" "tap.linkerd.io" }}
{{- /* read with defaults, so an upgrade with --reuse-values from a chart without rbac still renders */}}
{{- $rbac := .Values.rbac | default dict }}
{{- range (dig "extraApiGroups" list $rbac) }}
{{- if or (eq . "") (eq . "*") }}
{{- fail "rbac.extraApiGroups can't hold \"\" or \"*\", either would reach pod and node subresources like nodes/proxy" }}
{{- end }}
{{- if has . $never }}
{{- fail (printf "rbac.extraApiGroups can't hold %s, the agent never reads it: its objects hold secrets or live traffic" .) }}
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
{{- if or (eq . "") (eq . "*") }}
{{- fail "rbac.renderedGroups can't hold \"\" or \"*\", either would reach pod and node subresources like nodes/proxy" }}
{{- end }}
{{- if has . $never }}
{{- fail (printf "rbac.renderedGroups can't hold %s, the agent never reads it: its objects hold secrets or live traffic" .) }}
{{- end }}
{{- $groups = append $groups . }}
{{- end }}
{{- else }}
{{- /* a group an aggregated API serves, an APIService with a Service, is opt-in even when a CRD has it too, since the APIService takes its version
and every resource there would grant its subresources; rbac.extraApiGroups, added above, opts one in */}}
{{- $aggregated := list }}
{{- $apiServices := lookup "apiregistration.k8s.io/v1" "APIService" "" "" | default dict }}
{{- range (dig "items" list $apiServices) }}
{{- if (dig "spec" "service" nil .) }}
{{- $aggregated = append $aggregated (dig "spec" "group" "" .) }}
{{- end }}
{{- end }}
{{- $crds := lookup "apiextensions.k8s.io/v1" "CustomResourceDefinition" "" "" }}
{{- range (dig "items" list $crds) }}
{{- if not (or (has .spec.group $never) (has .spec.group $aggregated)) }}
{{- $groups = append $groups .spec.group }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- $groups | uniq | sortAlpha | toJson }}
{{- end -}}

{{/* how the ClusterRole gets its custom resource groups: lookup when the chart looks every CRD's group up at install, rendered when it was rendered without a cluster
and takes rbac.renderedGroups, off with rbac.customResourceGroups=false, manual with rbac.create=false, when you apply the ClusterRole yourself;
the agent's command for a group it can't read follows it */}}
{{- define "setdrift-agent.rbacGroups" -}}
{{- if not (dig "create" true (.Values.rbac | default dict)) }}manual
{{- else if not (dig "customResourceGroups" true (.Values.rbac | default dict)) }}off
{{- else if include "setdrift-agent.rendered" . }}rendered
{{- else }}lookup
{{- end }}
{{- end -}}

{{/* the egress rule for DNS: the DNS pods, a NodeLocal DNSCache's pods, and on port 53 the DNS addresses in networkPolicy.dns.cidrs
or, empty, the kube-dns Service's address, else the .10 of the kubernetes Service's range (EKS Auto Mode has no kube-dns Service, its CoreDNS answers there on each node);
rendered without a cluster, the private ranges stand in, so DNS works on every cloud and still can't reach a public address */}}
{{- define "setdrift-agent.dnsEgress" -}}
{{- $np := .Values.networkPolicy | default dict }}
{{- $ns := dig "dns" "namespaceSelector" dict $np }}
{{- $cidrs := dig "dns" "cidrs" list $np }}
{{- if not $cidrs }}
{{- $ip := dig "spec" "clusterIP" "" (lookup "v1" "Service" "kube-system" "kube-dns") }}
{{- if not $ip }}
{{- $api := dig "spec" "clusterIP" "" (lookup "v1" "Service" "default" "kubernetes") }}
{{- if and $api (not (contains ":" $api)) }}
{{- $ip = printf "%s.10" (regexReplaceAll "\\.[0-9]+$" $api "") }}
{{- end }}
{{- end }}
{{- if $ip }}
{{- $cidrs = list (printf "%s/%s" $ip (ternary "128" "32" (contains ":" $ip))) }}
{{- else if include "setdrift-agent.rendered" . }}
{{- $cidrs = list "10.0.0.0/8" "100.64.0.0/10" "172.16.0.0/12" "192.168.0.0/16" "fc00::/7" }}
{{- end }}
{{- end -}}
# DNS
- to:
    - namespaceSelector:
        {{- toYaml $ns | nindent 8 }}
      podSelector:
        {{- toYaml (dig "dns" "podSelector" dict $np) | nindent 8 }}
    {{- with (dig "dns" "nodeLocalPodSelector" dict $np) }}
    # NodeLocal DNSCache, where pods' DNS goes to a cache on their node, like GKE's node-local-dns
    - namespaceSelector:
        {{- toYaml $ns | nindent 8 }}
      podSelector:
        {{- toYaml . | nindent 8 }}
    {{- end }}
    {{- if $cidrs }}
    # DNS by address, for DNS no pod serves, like EKS Auto Mode's CoreDNS on each node
    {{- end }}
    {{- range $cidrs }}
    - ipBlock:
        cidr: {{ . }}
    {{- end }}
  ports:
    - port: 53
      protocol: UDP
    - port: 53
      protocol: TCP
{{- end -}}

{{/* "true" when the cluster's nodes are EC2 instances, by their provider ID, to point at EKS's own advice */}}
{{- define "setdrift-agent.onEKS" -}}
{{- range (dig "items" list (lookup "v1" "Node" "" "")) }}{{ if hasPrefix "aws://" (dig "spec" "providerID" "" .) }}true{{ break }}{{ end }}{{ end -}}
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

{{/* the PriorityClass the agent's pods run with: priorityClassName, else the release's own when priorityClass.create, else none; read with defaults, so an upgrade with --reuse-values from a chart without them still renders */}}
{{- define "setdrift-agent.priorityClassName" -}}
{{- if .Values.priorityClassName }}
{{- .Values.priorityClassName }}
{{- else if dig "create" false (.Values.priorityClass | default dict) }}
{{- include "setdrift-agent.name" . }}
{{- end }}
{{- end -}}

{{/* refuses a retired gatekeeper beside the chart's own collector, the pair two things leave
helm upgrade --reuse-values keeps the old chart's defaults, so the gatekeeper stays on its old digest while image.tag "" moves the collector to this appVersion,
and a chart whose own default gatekeeper is retired, which a release must not ship; either way the old contract locks down on the new snapshot schema
each retired gatekeeper, by digest or by tag when there's no digest, maps to the last agent version its contract knows
a collector you pin by image.tag or image.digest is yours and passes */}}
{{- define "setdrift-agent.gatekeeperRetired" -}}
{{- $digests := dict
  "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16" "v0.6.1"
}}
{{- $tags := dict
  "v0.1.1" "v0.6.1"
}}
{{- $image := dig "image" dict (.Values.gatekeeper | default dict) }}
{{- $digest := dig "digest" "" $image | toString }}
{{- $tag := dig "tag" "" $image | toString }}
{{- $name := $digest }}
{{- $last := get $digests $digest }}
{{- if not $digest }}
{{- $name = $tag }}
{{- $last = get $tags $tag }}
{{- end }}
{{- $agent := .Values.image | default dict }}
{{- if and $last (not (dig "tag" "" $agent)) (not (dig "digest" "" $agent)) }}
{{- if not (regexMatch "^v?[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?(\\+[0-9A-Za-z.-]+)?$" .Chart.AppVersion) }}
{{- fail (printf "the chart's appVersion %q isn't a semantic version, so the chart can't tell whether gatekeeper %s fits its collector. Set image.tag, or set gatekeeper.image.digest to a newer gatekeeper release" .Chart.AppVersion $name) }}
{{- end }}
{{- if gt ((semver .Chart.AppVersion).Compare (semver $last)) 0 }}
{{- fail (printf "gatekeeper %s is retired. Its contract knows agents up to %s and locks down on agent %s snapshots. After helm upgrade --reuse-values, which keeps the old chart's defaults, upgrade with --reset-then-reuse-values or with your values file instead. If this chart's own default gatekeeper is retired, set gatekeeper.image.digest to a newer gatekeeper release" $name $last .Chart.AppVersion) }}
{{- end }}
{{- end }}
{{- end -}}

{{/* refuses a gatekeeper beside a collector older than its contract needs, the pair an agent pinned by image.tag leaves when the chart's default gatekeeper moves on
a newer contract can refuse what an older collector leaves in, gatekeeper v0.2.1 refuses a Secret's copy in an annotation, like Rancher's and k3s's objectset.rio.cattle.io/applied, which only collectors from v0.7.0 on drop
$needs maps each gatekeeper version that needs a newer collector to the first agent version it fits, and holds for every gatekeeper from it on until the next
versions compare by semver, with or without the v, and a prerelease counts as its release, so v0.2.1-rc.1 needs what v0.2.1 does and agent v0.7.0-rc.1 fits it
a gatekeeper pinned by digest is told by $digests, which maps each released digest to its version; one not listed is told by the tag beside it, as the chart's own default pins both, and passes when that tag isn't a version
a collector pinned by image.digest alone has no version to compare and passes */}}
{{- define "setdrift-agent.gatekeeperNeeds" -}}
{{- $needs := list (list "0.2.1" "0.7.0") }}
{{- $digests := dict "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16" "0.1.1" "sha256:dfeb89985713c2708d936ba59012a1eab5124b2feb69b3a0550be197ffa58196" "0.2.1" }}
{{- $semver := "^v?[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?(\\+[0-9A-Za-z.-]+)?$" }}
{{- $image := dig "image" dict (.Values.gatekeeper | default dict) }}
{{- $digest := dig "digest" "" $image | toString }}
{{- $tag := dig "tag" "" $image | toString }}
{{- $name := $tag }}
{{- $version := $tag }}
{{- if $digest }}
{{- $name = $digest }}
{{- $version = get $digests $digest }}
{{- if and (not $version) (regexMatch $semver $tag) }}
{{- $name = printf "%s (%s)" $tag $digest }}
{{- $version = $tag }}
{{- end }}
{{- else if and $tag (not (regexMatch $semver $tag)) }}
{{- fail (printf "gatekeeper.image.tag %q isn't a version like v0.2.1, so the chart can't tell which agent its contract needs. Set gatekeeper.image.tag to a version, or set gatekeeper.image.digest to the gatekeeper release you want" $tag) }}
{{- end }}
{{- $first := "" }}
{{- if $version }}
{{- $core := regexReplaceAll "[-+].*$" (trimPrefix "v" $version) "" }}
{{- range $needs }}
{{- if ge ((semver $core).Compare (semver (index . 0))) 0 }}
{{- $first = index . 1 }}
{{- end }}
{{- end }}
{{- end }}
{{- $agentImage := .Values.image | default dict }}
{{- $agent := dig "tag" "" $agentImage | toString }}
{{- if and $first (not (dig "digest" "" $agentImage)) }}
{{- if not $agent }}
{{- $agent = .Chart.AppVersion }}
{{- end }}
{{- if not (regexMatch $semver $agent) }}
{{- fail (printf "agent %q isn't a version like v%s, so the chart can't tell whether gatekeeper %s fits it. Set image.tag to v%s or newer, or set gatekeeper.image.digest to the gatekeeper release that fits your agent" $agent $first $name $first) }}
{{- end }}
{{- if lt ((semver (regexReplaceAll "[-+].*$" (trimPrefix "v" $agent) "")).Compare (semver $first)) 0 }}
{{- fail (printf "gatekeeper %s needs agent v%s or newer: its contract refuses a Secret's copy in an annotation, like Rancher's objectset.rio.cattle.io/applied, which agent %s leaves in, and it would lock down. Set image.tag to v%s or newer, or set gatekeeper.image.digest to the gatekeeper release that fits agent %s" $name $first $agent $first $agent) }}
{{- end }}
{{- end }}
{{- end -}}

{{/* "true" when the chart makes its tokens and exec admission policies: accessPolicies.enabled, on unless set false, on Kubernetes 1.30 or later, where ValidatingAdmissionPolicy is v1;
read with defaults, so an upgrade with --reuse-values from a chart without accessPolicies still makes them */}}
{{- define "setdrift-agent.accessPolicies" -}}
{{- $on := dig "enabled" true (.Values.accessPolicies | default dict) }}
{{- if not (kindIs "bool" $on) }}
{{- fail "accessPolicies.enabled must be true or false" }}
{{- end }}
{{- if and $on (semverCompare ">=1.30.0-0" .Capabilities.KubeVersion.Version) }}true{{ end -}}
{{- end -}}
