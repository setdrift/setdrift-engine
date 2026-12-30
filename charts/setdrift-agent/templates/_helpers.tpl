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

{{/* the cloud the agent reads, aws, azure or gcp, empty when cloud.enabled is off; checks every cloud.* value first, so a value the cloud would refuse fails the render, not the install */}}
{{- define "setdrift-agent.cloud" -}}
{{- $c := .Values.cloud | default dict }}
{{- if dig "enabled" false $c }}
{{- if eq (include "setdrift-agent.topology" .) "split" }}
{{- fail "cloud.enabled: cloud reads in the Guarded install come in the next release; set cloud.enabled false, or install with topology single" }}
{{- end }}
{{- $p := dig "provider" "" $c }}
{{- if not (has $p (list "aws" "azure" "gcp")) }}
{{- fail "cloud.provider must be aws, azure or gcp with cloud.enabled" }}
{{- end }}
{{- $name := dig "cluster" "" $c | toString }}
{{- $loc := dig "location" "" $c | toString }}
{{- $project := dig "project" "" $c | toString }}
{{- $rg := dig "resourceGroup" "" $c | toString }}
{{- $guid := "^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$" }}
{{- if not $name }}
{{- fail (printf "cloud.cluster is required with cloud.enabled: the cluster's name in %s" (get (dict "aws" "EKS" "azure" "AKS" "gcp" "GKE") $p)) }}
{{- end }}
{{- if eq $p "aws" }}
{{- /* EKS names, regions and role ARNs, as the EKS and IAM APIs take them */}}
{{- if not (regexMatch "^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$" $name) }}
{{- fail "cloud.cluster must be an EKS cluster name: up to 100 letters, digits, - and _, starting with a letter or digit" }}
{{- end }}
{{- if and $loc (not (regexMatch "^[a-z]{2}(-[a-z]+)+-[0-9]+$" $loc)) }}
{{- fail "cloud.location must be an AWS region, like us-east-1, or empty for the region in the pod's token" }}
{{- end }}
{{- if or $project $rg }}
{{- fail "cloud.project and cloud.resourceGroup are for AKS and GKE; leave them empty with cloud.provider aws" }}
{{- end }}
{{- with dig "aws" "roleArn" "" $c }}
{{- if not (regexMatch "^arn:aws(-cn|-us-gov|-iso|-iso-b|-iso-e|-iso-f|-eusc)?:iam::[0-9]{12}:role/([A-Za-z0-9+=,.@_-]+/)*[A-Za-z0-9+=,.@_-]{1,64}$" .) }}
{{- fail "cloud.aws.roleArn must be an IAM role ARN, like arn:aws:iam::111122223333:role/sd-aws-cloudread-role, or empty for EKS Pod Identity" }}
{{- end }}
{{- end }}
{{- if and (eq $.Values.destination.type "s3") $.Values.s3.credentialsSecret }}
{{- fail "cloud.enabled with cloud.provider aws signs in through EKS Pod Identity or IRSA, and the agent refuses static AWS keys in its environment; clear s3.credentialsSecret so the upload uses the same identity, or set cloud.enabled false" }}
{{- end }}
{{- else if eq $p "azure" }}
{{- /* AKS names, resource groups, locations and subscription ids, as ARM takes them */}}
{{- if not (regexMatch "^[A-Za-z0-9]([A-Za-z0-9_-]{0,61}[A-Za-z0-9])?$" $name) }}
{{- fail "cloud.cluster must be an AKS cluster name: up to 63 letters, digits, - and _, starting and ending with a letter or digit" }}
{{- end }}
{{- if not $rg }}
{{- fail "cloud.resourceGroup is required with cloud.provider azure: the AKS cluster's resource group, not its MC_ node resource group" }}
{{- end }}
{{- if or (gt (len $rg) 90) (not (regexMatch "^[-\\w.()\\p{L}\\p{N}]*[-\\w()\\p{L}\\p{N}]$" $rg)) }}
{{- fail "cloud.resourceGroup must be an Azure resource group name: up to 90 letters, digits, -, _, ., ( and ), not ending in ." }}
{{- end }}
{{- if and $loc (not (regexMatch "^[a-z][a-z0-9]{1,39}$" $loc)) }}
{{- fail "cloud.location must be an Azure location, like eastus2, or empty" }}
{{- end }}
{{- if and $project (not (regexMatch $guid $project)) }}
{{- fail "cloud.project must be the AKS cluster's subscription id, a GUID, or empty to take it from the nodes" }}
{{- end }}
{{- $id := dig "azure" "clientId" "" $c }}
{{- if not $id }}
{{- fail "cloud.azure.clientId is required with cloud.provider azure: the client id of the managed identity the agent signs in as through Entra Workload ID" }}
{{- end }}
{{- if not (regexMatch $guid $id) }}
{{- fail "cloud.azure.clientId must be a client id, a GUID" }}
{{- end }}
{{- else }}
{{- /* GKE names, locations and project ids, as the GKE API takes them */}}
{{- if not (regexMatch "^[a-z]([-a-z0-9]{0,38}[a-z0-9])?$" $name) }}
{{- fail "cloud.cluster must be a GKE cluster name: up to 40 lowercase letters, digits and -, starting with a letter" }}
{{- end }}
{{- if not $loc }}
{{- fail "cloud.location is required with cloud.provider gcp: the GKE cluster's region or zone, like us-central1 or us-central1-a" }}
{{- end }}
{{- if not (regexMatch "^[a-z]+-[a-z]+[0-9]+(-[a-z])?$" $loc) }}
{{- fail "cloud.location must be a GCP region or zone, like us-central1 or us-central1-a" }}
{{- end }}
{{- if and $project (not (regexMatch "^[a-z][a-z0-9-]{4,28}[a-z0-9]$" $project)) }}
{{- fail "cloud.project must be a GCP project id: 6 to 30 lowercase letters, digits and -, starting with a letter, or empty to take it from the nodes" }}
{{- end }}
{{- if $rg }}
{{- fail "cloud.resourceGroup is for AKS; leave it empty with cloud.provider gcp" }}
{{- end }}
{{- end }}
{{- if and (ne $p "aws") (dig "aws" "roleArn" "" $c) }}
{{- fail "cloud.aws.roleArn is for EKS; leave it empty unless cloud.provider is aws" }}
{{- end }}
{{- if and (ne $p "azure") (dig "azure" "clientId" "" $c) }}
{{- fail "cloud.azure.clientId is for AKS; leave it empty unless cloud.provider is azure" }}
{{- end }}
{{- $t := dig "timeout" "60s" $c | toString }}
{{- if or (not (regexMatch "^([0-9]+(\\.[0-9]+)?(ms|s|m|h))+$" $t)) (regexMatch "^[0.]+(ms|s|m|h)$" $t) }}
{{- fail "cloud.timeout must be a duration more than zero, like 60s or 2m" }}
{{- end }}
{{- range (dig "egress" "cidrs" list $c) }}
{{- if not (regexMatch "^(([0-9]{1,3}\\.){3}[0-9]{1,3}/[0-9]{1,2}|[0-9a-fA-F:]+:[0-9a-fA-F:.]*/[0-9]{1,3})$" (toString .)) }}
{{- fail (printf "cloud.egress.cidrs: %v isn't a CIDR, like 203.0.113.0/24" .) }}
{{- end }}
{{- end }}
{{- /* the agent's ServiceAccount carries the identity, so an annotation set twice must agree */}}
{{- $sa := .Values.serviceAccount.annotations | default dict }}
{{- range $k, $v := (include "setdrift-agent.cloudAnnotations" . | fromYaml) }}
{{- if and (hasKey $sa $k) (ne (toString (get $sa $k)) (toString $v)) }}
{{- fail (printf "serviceAccount.annotations sets %s to %v and the cloud.* values to %v; set it in one place" $k (get $sa $k) $v) }}
{{- end }}
{{- end }}
{{- $p }}
{{- end }}
{{- end -}}

{{/* the ServiceAccount annotations the cloud.* values add: IRSA's role, or Entra Workload ID's client id; Pod Identity and GKE need none */}}
{{- define "setdrift-agent.cloudAnnotations" -}}
{{- $c := .Values.cloud | default dict }}
{{- if dig "enabled" false $c }}
{{- with dig "aws" "roleArn" "" $c }}
eks.amazonaws.com/role-arn: {{ . | quote }}
{{- end }}
{{- with dig "azure" "clientId" "" $c }}
azure.workload.identity/client-id: {{ . | quote }}
{{- end }}
{{- end }}
{{- end -}}
