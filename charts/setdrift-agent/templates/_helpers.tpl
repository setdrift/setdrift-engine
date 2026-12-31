{{/* the name every object of the release takes; a release name ending in -roles or -crds is refused, the role syncer's names end in them,
so acme-crds's own ClusterRole would be release acme's syncer-written role; rolesync.Names refuses it the same */}}
{{- define "setdrift-agent.name" -}}
{{- if or (hasSuffix "-roles" .Release.Name) (hasSuffix "-crds" .Release.Name) }}
{{- fail (printf "release name %q ends in -roles or -crds, the suffixes of the role syncer's names, so its objects could be another release's. Pick a name that doesn't, like %s-agent" .Release.Name (.Release.Name | trimSuffix "-roles" | trimSuffix "-crds")) }}
{{- end }}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* the name the role syncer's CronJob and Jobs take before their suffixes: the release's name, or for one longer than 46 characters
its first 37 and the first 8 hex digits of its SHA-256, so the CronJob's name stays within the 52 characters Kubernetes allows and each Job's within 63,
and two long names that start the same still differ; rolesync.Names works it out the same */}}
{{- define "setdrift-agent.runBase" -}}
{{- $r := include "setdrift-agent.name" . }}
{{- if gt (len $r) 46 }}
{{- printf "%s-%s" (trunc 37 $r | trimSuffix "-") (trunc 8 (sha256sum $r)) }}
{{- else }}
{{- $r }}
{{- end }}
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

{{/* the custom resources the agent reads with rbac.syncRoles=false, as rules, one per group, each resource named, never "*":
every CRD's plural when the chart is installed or upgraded, or without a cluster each of rbac.renderedGroups' resources, from setdrift-agent.renderedResources;
the built-in groups are setdrift-agent.builtinRules, and rbac.extraApiResources adds its resources one by one, in rules of their own */}}
{{- define "setdrift-agent.crdRules" -}}
{{- /* never granted: aks.clusterconfig.azure.com and clusterconfig.azure.com hold the protected settings and Git credentials Azure sends AKS and Arc clusters
(https://learn.microsoft.com/en-us/azure/azure-arc/kubernetes/conceptual-data-exchange), and tap.linkerd.io streams live traffic, which isnt configuration */}}
{{- $never := list "aks.clusterconfig.azure.com" "clusterconfig.azure.com" "tap.linkerd.io" }}
{{- /* read with defaults, so an upgrade with --reuse-values from a chart without rbac still renders */}}
{{- $rbac := .Values.rbac | default dict }}
{{- $byGroup := dict }}
{{- if (dig "customResourceGroups" true $rbac) }}
{{- /* without a cluster to look CRDs up in, as under Argo CD or helm template, lookup gives nothing, so the common groups stand in */}}
{{- if (include "setdrift-agent.rendered" .) }}
{{- /* and the render fails unless the CRD groups are named, so a role that can't read the cluster's custom resources is never quiet */}}
{{- if not (or (dig "extraApiResources" list $rbac) (dig "renderedGroupsOnly" false $rbac)) }}
{{- fail `rendered without a cluster (Argo CD, helm template, a client dry run), so the chart can't look up your CRDs and the agent would read only the common groups in rbac.renderedGroups. List your CRDs' resources in rbac.extraApiResources, from kubectl api-resources --api-group=GROUP -o name, or set rbac.renderedGroupsOnly=true to read only rbac.renderedGroups; or set rbac.customResourceGroups=false to read no custom resources; or leave rbac.syncRoles on, which reads every CRD wherever the chart is rendered` }}
{{- end }}
{{- $known := include "setdrift-agent.renderedResources" . | fromJson }}
{{- range (dig "renderedGroups" list $rbac) }}
{{- if or (eq . "") (eq . "*") }}
{{- fail "rbac.renderedGroups can't hold \"\" or \"*\", either would reach pod and node subresources like nodes/proxy" }}
{{- end }}
{{- if has . $never }}
{{- fail (printf "rbac.renderedGroups can't hold %s, the agent never reads it: its objects hold secrets or live traffic" .) }}
{{- end }}
{{- if or (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" (toString .))) (gt (len (toString .)) 253) }}
{{- fail (printf "rbac.renderedGroups: %q isn't an API group, a lowercase DNS name like cert-manager.io" .) }}
{{- end }}
{{- /* the agent never grants every resource of a group, so a group the chart doesn't know the resources of is named one resource at a time */}}
{{- if not (hasKey $known .) }}
{{- fail (printf "rbac.renderedGroups: the chart doesn't know the resources of %s, and never grants a whole group; take it out of rbac.renderedGroups and name each of its resources in rbac.extraApiResources, from kubectl api-resources --api-group=%s -o name" . .) }}
{{- end }}
{{- $_ := set $byGroup . (get $known .) }}
{{- end }}
{{- else }}
{{- /* a group an aggregated API serves, an APIService with a Service, is opt-in even when a CRD has it too, since the APIService takes its version
and can serve resources no CRD defines; rbac.extraApiResources opts its resources in one by one */}}
{{- $aggregated := list }}
{{- $apiServices := lookup "apiregistration.k8s.io/v1" "APIService" "" "" | default dict }}
{{- range (dig "items" list $apiServices) }}
{{- if (dig "spec" "service" nil .) }}
{{- $aggregated = append $aggregated (dig "spec" "group" "" .) }}
{{- end }}
{{- end }}
{{- $crds := lookup "apiextensions.k8s.io/v1" "CustomResourceDefinition" "" "" }}
{{- range (dig "items" list $crds) }}
{{- $g := dig "spec" "group" "" . | toString }}
{{- $plural := dig "spec" "names" "plural" "" . | toString }}
{{- if and $g $plural (not (or (has $g $never) (has $g $aggregated))) }}
{{- $_ := set $byGroup $g (append (get $byGroup $g | default list) $plural) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- range $g := keys $byGroup | sortAlpha }}
- apiGroups: [{{ $g | quote }}]
  resources: {{ get $byGroup $g | uniq | sortAlpha | toJson }}
  verbs: [get, list, watch]
{{- end }}
{{- end -}}

{{/* the resources of each group in rbac.renderedGroups' default, which stand in for the cluster's CRDs without a cluster to look them up in, as a JSON object;
runtime state, like Argo Workflows' task results, is left out, as the collector skips it */}}
{{- define "setdrift-agent.renderedResources" -}}
{{- dict
  "approuting.kubernetes.azure.com" (list "nginxingresscontrollers")
  "argoproj.io" (list "analysisruns" "analysistemplates" "applications" "applicationsets" "appprojects" "clusteranalysistemplates" "clusterworkflowtemplates" "cronworkflows" "eventbus" "eventsources" "experiments" "rollouts" "sensors" "workfloweventbindings" "workflows" "workflowtemplates")
  "cert-manager.io" (list "certificaterequests" "certificates" "clusterissuers" "issuers")
  "eks.amazonaws.com" (list "nodeclasses")
  "elbv2.k8s.aws" (list "ingressclassparams" "targetgroupbindings")
  "external-secrets.io" (list "clusterexternalsecrets" "clustersecretstores" "externalsecrets" "pushsecrets" "secretstores")
  "gateway.networking.k8s.io" (list "backendtlspolicies" "gatewayclasses" "gateways" "grpcroutes" "httproutes" "referencegrants" "tcproutes" "tlsroutes" "udproutes")
  "helm.toolkit.fluxcd.io" (list "helmreleases")
  "image.toolkit.fluxcd.io" (list "imagepolicies" "imagerepositories" "imageupdateautomations")
  "karpenter.k8s.aws" (list "ec2nodeclasses")
  "karpenter.sh" (list "nodeclaims" "nodepools")
  "keda.sh" (list "clustertriggerauthentications" "scaledjobs" "scaledobjects" "triggerauthentications")
  "kustomize.toolkit.fluxcd.io" (list "kustomizations")
  "kyverno.io" (list "cleanuppolicies" "clustercleanuppolicies" "clusterpolicies" "globalcontextentries" "policies" "policyexceptions")
  "monitoring.coreos.com" (list "alertmanagerconfigs" "alertmanagers" "podmonitors" "probes" "prometheusagents" "prometheuses" "prometheusrules" "scrapeconfigs" "servicemonitors" "thanosrulers")
  "networking.istio.io" (list "destinationrules" "envoyfilters" "gateways" "proxyconfigs" "serviceentries" "sidecars" "virtualservices" "workloadentries" "workloadgroups")
  "notification.toolkit.fluxcd.io" (list "alerts" "providers" "receivers")
  "policy.networking.k8s.io" (list "adminnetworkpolicies" "baselineadminnetworkpolicies")
  "security.istio.io" (list "authorizationpolicies" "peerauthentications" "requestauthentications")
  "snapshot.storage.k8s.io" (list "volumesnapshotclasses" "volumesnapshotcontents" "volumesnapshots")
  "source.toolkit.fluxcd.io" (list "buckets" "gitrepositories" "helmcharts" "helmrepositories" "ocirepositories")
  "traefik.io" (list "ingressroutes" "ingressroutetcps" "ingressrouteudps" "middlewares" "middlewaretcps" "serverstransports" "serverstransporttcps" "tlsoptions" "tlsstores" "traefikservices")
| toJson }}
{{- end -}}

{{/* how the ClusterRole gets its custom resource groups: sync with rbac.syncRoles, the default, when the role syncer writes them into a second ClusterRole on install, upgrade and hourly, lookup when the chart looks every CRD's group up at install, rendered when it was rendered without a cluster
and takes rbac.renderedGroups, off with rbac.customResourceGroups=false, manual with rbac.create=false, when you apply the ClusterRole yourself;
the agent's command for a group it can't read follows it */}}
{{- define "setdrift-agent.rbacGroups" -}}
{{- if not (dig "create" true (.Values.rbac | default dict)) }}manual
{{- else if not (dig "customResourceGroups" true (.Values.rbac | default dict)) }}off
{{- else if (include "setdrift-agent.syncRoles" .) }}sync
{{- else if include "setdrift-agent.rendered" . }}rendered
{{- else }}lookup
{{- end }}
{{- end -}}

{{/* true when the chart runs the role syncer, with rbac.create and rbac.syncRoles, the default; it writes the CRD groups, unless rbac.customResourceGroups=false,
and rbac.extraApiResources into the ClusterRole <release>-crds */}}
{{- define "setdrift-agent.syncRoles" -}}
{{- $rbac := .Values.rbac | default dict }}
{{- if and (dig "create" true $rbac) (dig "syncRoles" true $rbac) }}true{{ end -}}
{{- end -}}

{{/* rbac.extraApiResources checked, as a JSON list of {group, resource}, sorted: each one resource of one group, never a whole group, a wildcard,
a subresource, Secrets in any group, the core group, a built-in group or a group the agent never reads, the same the admission policy and the role syncer refuse;
rbac.extraApiGroups, which granted whole groups, fails with the list that stands in for it */}}
{{- define "setdrift-agent.extraResources" -}}
{{- $rbac := .Values.rbac | default dict }}
{{- $never := list "aks.clusterconfig.azure.com" "clusterconfig.azure.com" "tap.linkerd.io" }}
{{- $old := dig "extraApiGroups" list $rbac }}
{{- if $old }}
{{- $pairs := list }}
{{- $unknown := list }}
{{- $crds := lookup "apiextensions.k8s.io/v1" "CustomResourceDefinition" "" "" | default dict }}
{{- range $g := $old }}
{{- $found := false }}
{{- range (dig "items" list $crds) }}
{{- if eq (dig "spec" "group" "" .) $g }}
{{- $pairs = append $pairs (printf "{\"group\":%q,\"resource\":%q}" $g (dig "spec" "names" "plural" "" .)) }}
{{- $found = true }}
{{- end }}
{{- end }}
{{- if not $found }}
{{- $pairs = append $pairs (printf "{\"group\":%q,\"resource\":\"RESOURCE\"}" $g) }}
{{- $unknown = append $unknown (printf "kubectl api-resources --api-group=%s -o name" $g) }}
{{- end }}
{{- end }}
{{- $more := "" }}
{{- if $unknown }}
{{- $more = printf " Replace each RESOURCE with the resources you want read, one item each, from %s." (join " and " $unknown) }}
{{- end }}
{{- fail (printf "rbac.extraApiGroups is gone: it granted every resource of a group, and an aggregated API's group can serve resources that reach into workloads or hold Secrets. Name each resource instead in rbac.extraApiResources, and remove rbac.extraApiGroups. For the groups you have, that's --set-json 'rbac.extraApiGroups=null' --set-json 'rbac.extraApiResources=[%s]'.%s A CRD's group needs no entry with rbac.syncRoles, which reads every CRD" (join "," $pairs) $more) }}
{{- end }}
{{- $out := list }}
{{- range (dig "extraApiResources" list $rbac) }}
{{- if not (kindIs "map" .) }}
{{- fail (printf "rbac.extraApiResources takes one {group, resource} per item, like {group: usage.acme.example.com, resource: usages}, not %v" .) }}
{{- end }}
{{- $g := toString (dig "group" "" .) }}
{{- $r := toString (dig "resource" "" .) }}
{{- $lower := lower (trimSuffix "." $g) }}
{{- if eq $g "" }}
{{- fail (printf "rbac.extraApiResources can't name the core group, whose resources the chart names one by one: %s" $r) }}
{{- end }}
{{- if eq $g "*" }}
{{- fail "rbac.extraApiResources can't name the group \"*\", which would match the core group and its subresources" }}
{{- end }}
{{- range $never }}
{{- if or (eq $lower .) (hasSuffix (printf ".%s" .) $lower) }}
{{- fail (printf "rbac.extraApiResources can't name %s, the agent never reads %s: its objects hold secrets or live traffic" $g .) }}
{{- end }}
{{- end }}
{{- $builtin := list "admissionregistration.k8s.io" "apiextensions.k8s.io" "apiregistration.k8s.io" "apps" "authentication.k8s.io" "authorization.k8s.io"
  "autoscaling" "batch" "certificates.k8s.io" "coordination.k8s.io" "custom.metrics.k8s.io" "discovery.k8s.io" "events.k8s.io" "extensions"
  "external.metrics.k8s.io" "flowcontrol.apiserver.k8s.io" "internal.apiserver.k8s.io" "metrics.k8s.io" "networking.k8s.io" "node.k8s.io" "policy"
  "rbac.authorization.k8s.io" "resource.k8s.io" "scheduling.k8s.io" "storage.k8s.io" "storagemigration.k8s.io" }}
{{- if or (has $lower $builtin) (not (contains "." $lower)) }}
{{- fail (printf "rbac.extraApiResources can't name %s, a group the API server serves itself, or one without a dot: the chart's own role names the built-in resources it reads, and a newer chart adds new ones" $g) }}
{{- end }}
{{- /* the SaaS builds the opt-in's shell command from these names, so each is a DNS name, nothing else */}}
{{- if or (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" $g)) (gt (len $g) 253) }}
{{- fail (printf "rbac.extraApiResources: %q isn't an API group, a lowercase DNS name like usage.acme.example.com" $g) }}
{{- end }}
{{- if eq $r "*" }}
{{- fail (printf "rbac.extraApiResources can't name every resource of %s (\"*\"); name each one, from kubectl api-resources --api-group=%s -o name" $g $g) }}
{{- end }}
{{- if contains "/" $r }}
{{- fail (printf "rbac.extraApiResources can't name the subresource %s: subresources like a VM's console or pods/exec reach into workloads, and the agent never needs one" $r) }}
{{- end }}
{{- if eq (lower $r) "secrets" }}
{{- fail (printf "rbac.extraApiResources can't name secrets in %s, the agent never reads Secrets in any group" $g) }}
{{- end }}
{{- if or (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?$" $r)) (gt (len $r) 63) }}
{{- fail (printf "rbac.extraApiResources: %q in %s isn't a resource, the lowercase plural kubectl api-resources lists, like pods" $r $g) }}
{{- end }}
{{- $out = append $out (dict "group" $g "resource" $r) }}
{{- end }}
{{- $keys := list }}
{{- $byKey := dict }}
{{- range $out }}
{{- $k := printf "%s/%s" .group .resource }}
{{- $keys = append $keys $k }}
{{- $_ := set $byKey $k . }}
{{- end }}
{{- $sorted := list }}
{{- range ($keys | uniq | sortAlpha) }}
{{- $sorted = append $sorted (get $byKey .) }}
{{- end }}
{{- $sorted | toJson }}
{{- end -}}

{{/* the minute past each hour the role syncer runs, rbac.syncMinute when it's set, else 5 minutes before this cluster's hourly timer snapshot:
the agent places that snapshot by its IdentityOffset, the first 8 hex digits of the SHA-256 of the kube-system namespace's UID, as a number,
modulo capture.interval's seconds, and this works out the same, so the syncer's grants are in place for it;
rendered without a cluster, as under Argo CD, it's minute 55; an interval written other than as whole hours, minutes and seconds, like 1.5h, fails the render
unless rbac.syncMinute is set, rather than run the syncer at a minute that misses the snapshot */}}
{{- define "setdrift-agent.syncMinute" -}}
{{- $rbac := .Values.rbac | default dict }}
{{- $set := dig "syncMinute" nil $rbac }}
{{- if not (kindIs "invalid" $set) }}
{{- if or (not (or (kindIs "float64" $set) (kindIs "int64" $set) (kindIs "int" $set))) (lt (float64 $set) 0.0) (gt (float64 $set) 59.0) (ne (float64 $set) (floor $set)) }}
{{- fail (printf "rbac.syncMinute is the minute past each hour the role syncer runs, a whole number from 0 to 59, not %v" $set) }}
{{- end }}
{{- int $set }}
{{- else }}
{{- $minute := 55 }}
{{- $interval := toString (dig "interval" "1h" (.Values.capture | default dict)) }}
{{- $secs := 0 }}
{{- if not (regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $interval) }}
{{- fail (printf "capture.interval %s isn't written in whole hours, minutes and seconds, like 1h or 1h30m, so the chart can't work out the role syncer's minute the way the agent places its hourly snapshot; write it that way, or set rbac.syncMinute" $interval) }}
{{- end }}
{{- range (regexFindAll "[0-9]+[hms]" $interval -1) }}
{{- $n := int (trimSuffix "s" (trimSuffix "m" (trimSuffix "h" .))) }}
{{- $secs = add $secs (mul $n (ternary 3600 (ternary 60 1 (hasSuffix "m" .)) (hasSuffix "h" .))) }}
{{- end }}
{{- $ns := lookup "v1" "Namespace" "" "kube-system" }}
{{- $uid := dig "metadata" "uid" "" ($ns | default dict) }}
{{- if and $uid (gt $secs 0) }}
{{- $hex := dict "0" 0 "1" 1 "2" 2 "3" 3 "4" 4 "5" 5 "6" 6 "7" 7 "8" 8 "9" 9 "a" 10 "b" 11 "c" 12 "d" 13 "e" 14 "f" 15 }}
{{- $v := 0 }}
{{- range (splitList "" (trunc 8 (sha256sum $uid))) }}
{{- $v = add (mul $v 16) (get $hex .) }}
{{- end }}
{{- $offset := mod $v $secs }}
{{- $minute = mod (add (div (mod $offset 3600) 60) 55) 60 }}
{{- end }}
{{- $minute }}
{{- end }}
{{- end -}}

{{/* the rules rbac.extraApiResources adds with rbac.syncRoles=false, one per group with its resources named, reads only */}}
{{- define "setdrift-agent.extraRules" -}}
{{- $byGroup := dict }}
{{- range (include "setdrift-agent.extraResources" . | fromJsonArray) }}
{{- $_ := set $byGroup .group (append (get $byGroup .group | default list) .resource) }}
{{- end }}
{{- range $g := (keys $byGroup | sortAlpha) }}
- apiGroups: [{{ $g | quote }}]
  resources: {{ get $byGroup $g | toJson }}
  verbs: [get, list, watch]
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

{{/* refuses a retired gatekeeper beside a newer collector, the pair three things leave
helm upgrade --reuse-values keeps the old chart's defaults, so the gatekeeper stays on its old digest while image.tag "" moves the collector to this appVersion,
an agent you move with image.tag while the gatekeeper stays, and a chart whose own default gatekeeper is retired, which a release must not ship; any of them, the old contract locks down on the new snapshot schema
each retired gatekeeper, by digest or by tag when there's no digest, maps to the last agent version its contract knows; a digest not listed is told by the version tag beside it,
and every gatekeeper version before $before's first knows agents up to its second at most, so gatekeeper v0.2.1 or older locks down on agent v0.7.1
the collector is image.tag, or the chart's appVersion when image.tag is empty; one pinned by image.digest, or by a tag that isn't a version, has no version to compare and passes */}}
{{- define "setdrift-agent.gatekeeperRetired" -}}
{{- $digests := dict
  "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16" "v0.6.1"
  "sha256:dfeb89985713c2708d936ba59012a1eab5124b2feb69b3a0550be197ffa58196" "v0.7.0"
}}
{{- $tags := dict
  "v0.1.1" "v0.6.1"
  "v0.2.1" "v0.7.0"
}}
{{- $before := list "0.2.2" "v0.7.0" }}
{{- $semver := "^v?[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?(\\+[0-9A-Za-z.-]+)?$" }}
{{- $image := dig "image" dict (.Values.gatekeeper | default dict) }}
{{- $digest := dig "digest" "" $image | toString }}
{{- $tag := dig "tag" "" $image | toString }}
{{- $name := $digest }}
{{- $last := get $digests $digest }}
{{- if and (not $last) (regexMatch $semver $tag) }}
{{- if $digest }}
{{- $name = printf "%s (%s)" $tag $digest }}
{{- else }}
{{- $name = $tag }}
{{- end }}
{{- $last = get $tags (printf "v%s" (trimPrefix "v" $tag)) }}
{{- if and (not $last) (lt ((semver (regexReplaceAll "[-+].*$" (trimPrefix "v" $tag) "")).Compare (semver (index $before 0))) 0) }}
{{- $last = index $before 1 }}
{{- end }}
{{- end }}
{{- $agentImage := .Values.image | default dict }}
{{- $agent := dig "tag" "" $agentImage | toString }}
{{- $pinned := true }}
{{- if not $agent }}
{{- $agent = .Chart.AppVersion }}
{{- $pinned = false }}
{{- end }}
{{- if and $last (not (dig "digest" "" $agentImage)) (or (not $pinned) (regexMatch $semver $agent)) }}
{{- if not (regexMatch $semver $agent) }}
{{- fail (printf "the chart's appVersion %q isn't a semantic version, so the chart can't tell whether gatekeeper %s fits its collector. Set image.tag, or set gatekeeper.image.digest to a newer gatekeeper release" $agent $name) }}
{{- end }}
{{- if gt ((semver (regexReplaceAll "[-+].*$" (trimPrefix "v" $agent) "")).Compare (semver (trimPrefix "v" $last))) 0 }}
{{- fail (printf "gatekeeper %s is retired. Its contract knows agents up to %s and locks down on agent %s snapshots. Upgrade the agent and the gatekeeper together in one helm upgrade: after helm upgrade --reuse-values, which keeps the old chart's defaults, upgrade with --reset-then-reuse-values or with your values file instead, and don't pin gatekeeper.image.tag or gatekeeper.image.digest to an older gatekeeper than the chart's. If this chart's own default gatekeeper is retired, set gatekeeper.image.digest to a newer gatekeeper release" $name $last $agent) }}
{{- end }}
{{- end }}
{{- end -}}

{{/* the built-in groups' resources the agent reads, named one by one, so no rule grants a wildcard resource and with it a subresource like pods/exec; with rbac.syncRoles
a resource a newer Kubernetes adds shows in an UNREAD_GROUPS finding, and a newer chart adds it
coordination.k8s.io (leases) and events.k8s.io hold only runtime state the collector skips, so theyre not read */}}
{{- define "setdrift-agent.builtinRules" -}}
{{- $groups := dict
  "admissionregistration.k8s.io" (list "mutatingadmissionpolicies" "mutatingadmissionpolicybindings" "mutatingwebhookconfigurations" "validatingadmissionpolicies" "validatingadmissionpolicybindings" "validatingwebhookconfigurations")
  "apiextensions.k8s.io" (list "customresourcedefinitions")
  "apiregistration.k8s.io" (list "apiservices")
  "apps" (list "controllerrevisions" "daemonsets" "deployments" "replicasets" "statefulsets")
  "autoscaling" (list "horizontalpodautoscalers")
  "batch" (list "cronjobs" "jobs")
  "certificates.k8s.io" (list "certificatesigningrequests" "clustertrustbundles" "podcertificaterequests")
  "discovery.k8s.io" (list "endpointslices")
  "flowcontrol.apiserver.k8s.io" (list "flowschemas" "prioritylevelconfigurations")
  "internal.apiserver.k8s.io" (list "storageversions")
  "networking.k8s.io" (list "ingressclasses" "ingresses" "ipaddresses" "networkpolicies" "servicecidrs")
  "node.k8s.io" (list "runtimeclasses")
  "policy" (list "poddisruptionbudgets")
  "rbac.authorization.k8s.io" (list "clusterrolebindings" "clusterroles" "rolebindings" "roles")
  "resource.k8s.io" (list "deviceclasses" "devicetaintrules" "resourceclaims" "resourceclaimtemplates" "resourceslices")
  "scheduling.k8s.io" (list "priorityclasses")
  "storage.k8s.io" (list "csidrivers" "csinodes" "csistoragecapacities" "storageclasses" "volumeattachments" "volumeattributesclasses")
  "storagemigration.k8s.io" (list "storageversionmigrations")
}}
{{- range $g := keys $groups | sortAlpha }}
- apiGroups: [{{ $g | quote }}]
  resources: {{ get $groups $g | toJson }}
  verbs: [get, list, watch]
{{- end }}
{{- end -}}

{{/* the image the agent, its role syncer and its hook Job run, repository@digest when image.digest is set, so a moved tag can't change what runs */}}
{{- define "setdrift-agent.image" -}}
{{- with .Values.image.digest }}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" .) }}
{{- fail "image.digest must be sha256: and 64 hex digits" }}
{{- end }}
{{- printf "%s@%s" $.Values.image.repository . }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) }}
{{- end }}
{{- end -}}

{{/* the egress rule for the Kubernetes API server: networkPolicy.apiServer.cidrs, or the default/kubernetes EndpointSlice read at install, and without a cluster to read its ports anywhere */}}
{{- define "setdrift-agent.apiServerEgress" -}}
{{- $api := dig "apiServer" dict (.Values.networkPolicy | default dict) }}
{{- $apiCIDRs := dig "cidrs" list $api }}
{{- $apiPorts := dig "ports" list $api }}
{{- if not $apiCIDRs }}
{{- $slice := lookup "discovery.k8s.io/v1" "EndpointSlice" "default" "kubernetes" }}
{{- range (dig "endpoints" list $slice) }}
{{- range .addresses }}
{{- $apiCIDRs = append $apiCIDRs (printf "%s/%s" . (ternary "128" "32" (contains ":" .))) }}
{{- end }}
{{- end }}
{{- if $slice }}
{{- $apiPorts = list }}
{{- range (dig "ports" list $slice) }}
{{- $apiPorts = append $apiPorts .port }}
{{- end }}
{{- end }}
{{- end -}}
# the Kubernetes API server
- ports:
    {{- range $apiPorts }}
    - port: {{ . }}
      protocol: TCP
    {{- end }}
  {{- if $apiCIDRs }}
  to:
    {{- range $apiCIDRs }}
    - ipBlock:
        cidr: {{ . }}
    {{- end }}
  {{- end }}
{{- end -}}

{{/* the pod the role syncer's CronJob and the uninstall hook both run, the agent's image with its sync-roles command; .remove makes it the hook, which deletes the role */}}
{{- define "setdrift-agent.rolesyncPod" -}}
{{- $name := include "setdrift-agent.name" . }}
{{- $rbac := .Values.rbac | default dict }}
metadata:
  labels:
    {{- include "setdrift-agent.rolesyncSelector" . | nindent 4 }}
spec:
  serviceAccountName: {{ $name }}-roles
  restartPolicy: Never
  {{- with include "setdrift-agent.priorityClassName" . }}
  priorityClassName: {{ . }}
  {{- end }}
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: sync-roles
      image: {{ include "setdrift-agent.image" . | quote }}
      imagePullPolicy: {{ .Values.image.pullPolicy }}
      args:
        - sync-roles
        - {{ printf "--release=%s" $name | quote }}
        - {{ printf "--custom-resource-groups=%v" (dig "customResourceGroups" true $rbac) | quote }}
        {{- with (include "setdrift-agent.extraResources" . | fromJsonArray) }}
        {{- $pairs := list }}
        {{- range . }}{{ $pairs = append $pairs (printf "%s/%s" .group .resource) }}{{- end }}
        - {{ printf "--extra-api-resources=%s" (join "," $pairs) | quote }}
        {{- end }}
        {{- if .remove }}
        - --remove
        {{- end }}
      env:
        - name: POD_NAMESPACE
          valueFrom:
            fieldRef:
              fieldPath: metadata.namespace
      terminationMessagePolicy: FallbackToLogsOnError
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities:
          drop: [ALL]
      # a run reads the CRDs, the APIServices and /openapi/v3 once and writes one role; the CPU limit keeps a run's burst bounded, as every SetDrift container's is
      resources:
        requests:
          cpu: 10m
          memory: 32Mi
        limits:
          cpu: 100m
          memory: 128Mi
  {{- with .Values.nodeSelector }}
  nodeSelector:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with .Values.tolerations }}
  tolerations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with .Values.affinity }}
  affinity:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end }}

{{/* the labels the role syncer's pods carry, which its NetworkPolicy selects, another name than the agent's so neither selector or policy matches the other's pod */}}
{{- define "setdrift-agent.rolesyncSelector" -}}
app.kubernetes.io/name: setdrift-role-syncer
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* refuses a gatekeeper beside a collector older than its contract needs, the pair an agent pinned by image.tag leaves when the chart's default gatekeeper moves on
a newer contract can refuse what an older collector leaves in, gatekeeper v0.2.1 refuses a Secret's copy in an annotation, like Rancher's and k3s's objectset.rio.cattle.io/applied, which only collectors from v0.7.0 on drop
$needs maps each gatekeeper version that needs a newer collector to the first agent version it fits, and holds for every gatekeeper from it on until the next
versions compare by semver, with or without the v, and a prerelease counts as its release, so v0.2.1-rc.1 needs what v0.2.1 does and agent v0.7.0-rc.1 fits it
a gatekeeper pinned by digest is told by $digests, which maps each released digest to its version; one not listed is told by the tag beside it, as the chart's own default pins both, and passes when that tag isn't a version
a collector pinned by image.digest alone has no version to compare and passes */}}
{{- define "setdrift-agent.gatekeeperNeeds" -}}
{{- $needs := list (list "0.2.1" "0.7.0") }}
{{- $digests := dict "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16" "0.1.1" "sha256:dfeb89985713c2708d936ba59012a1eab5124b2feb69b3a0550be197ffa58196" "0.2.1" "sha256:80e728e0c5f7c07a5d562038be75888524b52ba97852cf47c90b5139b562d43f" "0.2.2" }}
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

{{/* the pod's annotations: cluster-autoscaler.kubernetes.io/safe-to-evict "true" when .evict, then podAnnotations over it, each value as text, so a false stays false (sprig's merge drops a false as empty) */}}
{{- define "setdrift-agent.podAnnotations" -}}
{{- $out := dict }}
{{- if .evict }}
{{- $_ := set $out "cluster-autoscaler.kubernetes.io/safe-to-evict" "true" }}
{{- end }}
{{- range $k, $v := (.root.Values.podAnnotations | default dict) }}
{{- $_ := set $out $k (toString $v) }}
{{- end }}
{{- with $out }}{{ toYaml . }}{{ end }}
{{- end }}
