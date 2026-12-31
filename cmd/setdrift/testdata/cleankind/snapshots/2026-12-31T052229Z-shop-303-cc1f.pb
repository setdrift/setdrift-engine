
setdrift.snapshot.v1alpha1 cc1f902ae37a6a9c14674eb663e506c9ïÕ◊Ÿ∞ÈÔê"â
shopv1.37.0kind*Ò
kindlocalself-managed*high2high:=

kubeconfig&API server on this machine (127.0.0.1)"local(:J

kubeconfig-context name kind-sd-g3-clean (kind's format)kind"local(:0
nodenode provider IDs kind://kind"local(
:=
object(objects written by field manager kubeadmkubeadm(:N
object9ConfigMap kube-system/kubeadm-config (built with kubeadm)kubeadm(:6
objectDaemonSet kube-system/kindnetkind"local(:D
object/RBAC named kubeadm: (kubeadm's bootstrap roles)kubeadm(*4
setdrift-cli$v0.7.1-0.20261231050737-ec25208fbebf2ú
v1	ConfigMapkube-public"cluster-info*$a45beeef-eb87-40f9-81ff-b463d6bf49e12ç{"apiVersion":"v1","data":{"kubeconfig":"apiVersion: v1\nclusters:\n- cluster:\n    certificate-authority-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCk1JSURCVENDQWUyZ0F3SUJBZ0lJUFVYWGVmbTJjVnd3RFFZSktvWklodmNOQVFFTEJRQXdGVEVUTUJFR0ExVUUKQXhNS2EzVmlaWEp1WlhSbGN6QWVGdzB5TmpFeU16RXdOVEUyTlRoYUZ3MHpOakV5TWpnd05USXhOVGhhTUJVeApFekFSQmdOVkJBTVRDbXQxWW1WeWJtVjBaWE13Z2dFaU1BMEdDU3FHU0liM0RRRUJBUVVBQTRJQkR3QXdnZ0VLCkFvSUJBUURiRFJBWURCaGlrYW0rWXpxUTc3VFc3WFBodlkza2Q0YmptZnpPQUszUFZFdVVKUzBMQUNBNndRWFcKc1lGQ0kyTmdPU0ZqRGxVY25HSzlOOWtYRUtueHRHaDlTMGVOYnl3Y0NLTVp6TE1JRk9oTE5vMWJIMDRiMVB1VgpxZHZrazdXcmVlYzc1VlgwdWZKRmFjNDBBSEVPQmJ6aGoxbk5nWEM1UkhjTmdpcUlmL2kyclRYVndoVVNobjMrCkVpdVlLNDdreVZFMFU2M0VtVEpLaDl4dTRMSXV6ZXNkVHgwZjNjTU13MWNFV0pDNTJwSEJWSlBzY0xpM0N0RXoKa2t0cXVqQmplWVFFMnpGSVRFeTZoeVM0TnF5TjdHWWVnMWNrZUIxWjgycG5vY2JxVEt4VzdIaFBvdk9nMTFlTwpHSVNjVUNlT01PR2dVTklhU0FNWE9BWFdhKzdQQWdNQkFBR2pXVEJYTUE0R0ExVWREd0VCL3dRRUF3SUNwREFQCkJnTlZIUk1CQWY4RUJUQURBUUgvTUIwR0ExVWREZ1FXQkJSekR2VHJaV0k4bm00RzV0ZFI0UXUzdnA1bmN6QVYKQmdOVkhSRUVEakFNZ2dwcmRXSmxjbTVsZEdWek1BMEdDU3FHU0liM0RRRUJDd1VBQTRJQkFRQU55ME14RHdQUApLTWlkZGVac0hSa0JKaEVpRXZjbjhiOEd5RUJ3QzFxZ0liTTdZZEdXbVQxTlhqNmFPUWw5QXpoSjZsQWdqWENmCmxLN002ZzNhZXZKNk5sNEV4cHo4TUtPQUorV1FRWW5iRlgwaHB1c3ROV0Z2WnhTMVEzVTVodSt5RytaWklZOUMKSXlRc1A2NVFRMkF1U0MyTXR6Ri93a1FuRjYvNnpxcFhkdDBpN2lrM3BXeU5aVFJnSFp0UXdtNmRndDR1dGZ4SgowQUZlWllPZzBZMzdEbnJpYmJnZFc5MnBqUDZSOVNQYndlRGg2OERSZ3hFN0lISXVFUGhxd0ZXK3JRQ0xIbkptCmEvZW04S01NaDB4MUdMaW1QbnAyQWhFcHpOZ3VFRGRrenpsd2E5THdPdVRiQjQrK3JBY0tIWFNobkFUSHJQYzAKWlZMc3Q2aklJTTZkCi0tLS0tRU5EIENFUlRJRklDQVRFLS0tLS0K\n    server: https://sd-g3-clean-control-plane:6443\n  name: \"\"\ncontexts: null\ncurrent-context: \"\"\nkind: Config\nusers: null\n"},"kind":"ConfigMap","metadata":{"name":"cluster-info","namespace":"kube-public"}}:%kubeadm
managedFieldskubeadmB
data.jws-kubeconfig-abcdefJ¨SECRET_IN_MANIFESTìholds what looks like a secret value in data.jws-kubeconfig-abcdef (a random-looking value cut into pieces); it was redacted, so this resource is kept out of the applied manifests. Move the value into a Secret and reference it (env valueFrom.secretKeyRef, or a Secret volume)R
kubeadmUpdate˚Ã◊ŸR)
kube-controller-managerUpdateÉÕ◊Ÿ2¿
v1	ConfigMapkube-system"coredns*$22df66c9-10ba-4c4c-979c-8e20a974633b2∞{"apiVersion":"v1","data":{"Corefile":".:53 {\n    errors\n    health {\n       lameduck 5s\n    }\n    ready\n    kubernetes cluster.local in-addr.arpa ip6.arpa {\n       pods insecure\n       fallthrough in-addr.arpa ip6.arpa\n       ttl 30\n    }\n    prometheus :9153\n    forward . /etc/resolv.conf {\n       max_concurrent 1000\n    }\n    cache 30 {\n       disable success cluster.local\n       disable denial cluster.local\n    }\n    loop\n    reload\n    loadbalance\n}\n"},"kind":"ConfigMap","metadata":{"name":"coredns","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2ñ
v1	ConfigMapkube-system"
kube-proxy*$2749e2f7-bfa6-490d-8b1f-219510a1324f2É{"apiVersion":"v1","data":{"config.conf":"apiVersion: kubeproxy.config.k8s.io/v1alpha1\nbindAddress: 0.0.0.0\nbindAddressHardFail: false\nclientConnection:\n  acceptContentTypes: \"\"\n  burst: 0\n  contentType: \"\"\n  kubeconfig: /var/lib/kube-proxy/kubeconfig.conf\n  qps: 0\nclusterCIDR: 10.244.0.0/16\nconfigSyncPeriod: 0s\nconntrack:\n  maxPerCore: 0\n  min: null\n  tcpBeLiberal: false\n  tcpCloseWaitTimeout: null\n  tcpEstablishedTimeout: null\n  udpStreamTimeout: 0s\n  udpTimeout: 0s\ndetectLocal:\n  bridgeInterface: \"\"\n  interfaceNamePrefix: \"\"\ndetectLocalMode: \"\"\nenableProfiling: false\nhealthzBindAddress: \"\"\nhostnameOverride: \"\"\niptables:\n  localhostNodePorts: null\n  masqueradeAll: false\n  masqueradeBit: null\n  minSyncPeriod: 1s\n  syncPeriod: 0s\nipvs:\n  excludeCIDRs: null\n  minSyncPeriod: 0s\n  scheduler: \"\"\n  strictARP: false\n  syncPeriod: 0s\n  tcpFinTimeout: 0s\n  tcpTimeout: 0s\n  udpTimeout: 0s\nkind: KubeProxyConfiguration\nlogging:\n  flushFrequency: 0\n  options:\n    json:\n      infoBufferSize: \"0\"\n    text:\n      infoBufferSize: \"0\"\n  verbosity: 0\nmetricsBindAddress: \"\"\nmode: iptables\nnftables:\n  masqueradeAll: false\n  masqueradeBit: null\n  minSyncPeriod: 0s\n  syncPeriod: 0s\nnodePortAddresses: null\noomScoreAdj: null\nportRange: \"\"\nshowHiddenMetricsForVersion: \"\"\nwinkernel:\n  enableDSR: false\n  forwardHealthCheckVip: false\n  networkName: \"\"\n  rootHnsEndpointName: \"\"\n  sourceVip: \"\"","kubeconfig.conf":"apiVersion: v1\nkind: Config\nclusters:\n- cluster:\n    certificate-authority: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt\n    server: https://sd-g3-clean-control-plane:6443\n  name: default\ncontexts:\n- context:\n    cluster: default\n    namespace: default\n    user: default\n  name: default\ncurrent-context: default\nusers:\n- name: default\n  user:\n    tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token"},"kind":"ConfigMap","metadata":{"labels":{"app":"kube-proxy"},"name":"kube-proxy","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊Ÿ2˝
v1	ConfigMapkube-system"kubeadm-config*$2fcf3cc0-b904-4d1b-817a-de864e47dfaa2ô{"apiVersion":"v1","data":{"ClusterConfiguration":"SETDRIFT_REDACTED"},"kind":"ConfigMap","metadata":{"name":"kubeadm-config","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmB
data.ClusterConfigurationJ´SECRET_IN_MANIFESTíholds what looks like a secret value in data.ClusterConfiguration (a random-looking value cut into pieces); it was redacted, so this resource is kept out of the applied manifests. Move the value into a Secret and reference it (env valueFrom.secretKeyRef, or a Secret volume)R
kubeadmUpdate˚Ã◊Ÿ2¢
v1	ConfigMapkube-system"kubelet-config*$5987aa93-4d21-4f2a-9aee-a7af757c29c32ã{"apiVersion":"v1","data":{"kubelet":"apiVersion: kubelet.config.k8s.io/v1beta1\nauthentication:\n  anonymous:\n    enabled: false\n  webhook:\n    cacheTTL: 0s\n    enabled: true\n  x509:\n    clientCAFile: /etc/kubernetes/pki/ca.crt\nauthorization:\n  mode: Webhook\n  webhook:\n    cacheAuthorizedTTL: 0s\n    cacheUnauthorizedTTL: 0s\ncgroupDriver: systemd\ncgroupRoot: /kubelet\nclusterDNS:\n- 10.96.0.10\nclusterDomain: cluster.local\ncontainerRuntimeEndpoint: \"\"\ncpuManagerReconcilePeriod: 0s\ncrashLoopBackOff: {}\nevictionHard:\n  imagefs.available: 0%\n  nodefs.available: 0%\n  nodefs.inodesFree: 0%\nevictionPressureTransitionPeriod: 0s\nfailSwapOn: false\nfileCheckFrequency: 0s\nhealthzBindAddress: 127.0.0.1\nhealthzPort: 10248\nhttpCheckFrequency: 0s\nimageGCHighThresholdPercent: 100\nimageMaximumGCAge: 0s\nimageMinimumGCAge: 0s\nkind: KubeletConfiguration\nlogging:\n  flushFrequency: 0\n  options:\n    json:\n      infoBufferSize: \"0\"\n    text:\n      infoBufferSize: \"0\"\n  verbosity: 0\nmemorySwap: {}\nnodeStatusReportFrequency: 0s\nnodeStatusUpdateFrequency: 0s\nrotateCertificates: true\nruntimeRequestTimeout: 0s\nshutdownGracePeriod: 0s\nshutdownGracePeriodCriticalPods: 0s\nstaticPodPath: /etc/kubernetes/manifests\nstreamingConnectionIdleTimeout: 0s\nsyncFrequency: 0s\nvolumeStatsAggPeriod: 0s\n"},"kind":"ConfigMap","metadata":{"name":"kubelet-config","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2Î
v1	ConfigMaplocal-path-storage"local-path-config*$7c7de4b7-1feb-443c-87eb-d2a595f1aede2¥{"apiVersion":"v1","data":{"config.json":"{\n        \"nodePathMap\":[\n        {\n                \"node\":\"DEFAULT_PATH_FOR_NON_LISTED_NODES\",\n                \"paths\":[\"/var/local-path-provisioner\"]\n        }\n        ]\n}","helperPod.yaml":"apiVersion: v1\nkind: Pod\nmetadata:\n  name: helper-pod\nspec:\n  priorityClassName: system-node-critical\n  tolerations:\n    - operator: Exists\n      effect: NoSchedule\n    - operator: Exists\n      effect: NoExecute\n  containers:\n  - name: helper-pod\n    image: docker.io/kindest/local-path-helper:v20260131-7181c60a\n    imagePullPolicy: IfNotPresent","setup":"#!/bin/sh\nset -eu\nmkdir -m 0777 -p \"$VOL_DIR\"","teardown":"#!/bin/sh\nset -eu\nrm -rf \"$VOL_DIR\""},"kind":"ConfigMap","metadata":{"name":"local-path-config","namespace":"local-path-storage"}}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2Î
v1	ConfigMapshop"app*$bb265045-2a13-41a8-8616-c833bed13c032x{"apiVersion":"v1","data":{"mode":"blue","port":"8080"},"kind":"ConfigMap","metadata":{"name":"app","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateèÕ◊Ÿ2Ã
v1	Namespace"default*$aab5b964-f924-4ce4-9422-4b7ec39026bf2D{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"default"}}:$
kubernetes
	namespacedefaultR 
kube-apiserverUpdate˘Ã◊Ÿ2‰
v1	Namespace"kube-node-lease*$107964e3-503b-466f-b770-552b6150930f2L{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-node-lease"}}:,
kubernetes
	namespacekube-node-leaseR 
kube-apiserverUpdate˘Ã◊Ÿ2ÿ
v1	Namespace"kube-public*$d7cb89a0-62ea-4fea-8388-79d4f405a16c2H{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-public"}}:(
kubernetes
	namespacekube-publicR 
kube-apiserverUpdate˘Ã◊Ÿ2ÿ
v1	Namespace"kube-system*$c03212e9-105c-4593-a4c3-38af79791da32H{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system"}}:(
kubernetes
	namespacekube-systemR 
kube-apiserverUpdate˘Ã◊Ÿ2Ì
v1	Namespace"local-path-storage*$aaf2cf17-5119-4bd8-a4d6-add769ee63f22O{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"local-path-storage"}}:$kind
namelocal-path-storageR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2Ø
v1	Namespace"shop*$7f88ed4a-09cc-4d20-a4ec-b35ad0ee510f2A{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shop"}}:R+
kubectl-client-side-applyUpdateèÕ◊Ÿ2∑
v1Servicekube-system"kube-dns*$bd398c25-4a81-4ac5-81df-dacb025976182®{"apiVersion":"v1","kind":"Service","metadata":{"annotations":{"prometheus.io/port":"9153","prometheus.io/scrape":"true"},"labels":{"k8s-app":"kube-dns","kubernetes.io/cluster-service":"true","kubernetes.io/name":"CoreDNS"},"name":"kube-dns","namespace":"kube-system"},"spec":{"ports":[{"name":"dns","port":53,"protocol":"UDP"},{"name":"dns-tcp","port":53},{"name":"metrics","port":9153}],"selector":{"k8s-app":"kube-dns"}}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊Ÿ2˚
v1Serviceshop"web*$431b0660-aa49-4b6f-ba90-8a5ad18ed3f12â{"apiVersion":"v1","kind":"Service","metadata":{"name":"web","namespace":"shop"},"spec":{"ports":[{"port":80}],"selector":{"app":"web"}}}:R+
kubectl-client-side-applyUpdateèÕ◊Ÿ2Ó
v1ServiceAccountkube-system"bootstrap-signer*$e0da42ca-ff5e-45d4-8fda-e2bcb014f7fd2l{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"bootstrap-signer","namespace":"kube-system"}}:%kubeadm
namebootstrap-signer2”
v1ServiceAccountkube-system"coredns*$40a88e6a-c174-4226-9f18-b688532ccc8f2c{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"coredns","namespace":"kube-system"}}:kubeadm
namecoredns2–
v1ServiceAccountkube-system"kindnet*$c05ed3d1-874f-4c2e-9f7c-42a4cc54bce02c{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"kindnet","namespace":"kube-system"}}:kind
namekindnet2‹
v1ServiceAccountkube-system"
kube-proxy*$1a3ba8ae-ff44-41f6-8a34-55faf29dedfc2f{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"kube-proxy","namespace":"kube-system"}}:kubeadm
name
kube-proxy2⁄
v1ServiceAccountlocal-path-storage"&local-path-provisioner-service-account*$25af7103-eaa5-4959-9089-44796f3485082â{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"local-path-provisioner-service-account","namespace":"local-path-storage"}}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2†
apps/v1	DaemonSetkube-system"kindnet*$c4fdb746-7c0a-4b5d-ba93-44da844addd22›{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"labels":{"app":"kindnet","k8s-app":"kindnet","tier":"node"},"name":"kindnet","namespace":"kube-system"},"spec":{"selector":{"matchLabels":{"app":"kindnet"}},"template":{"metadata":{"labels":{"app":"kindnet","k8s-app":"kindnet","tier":"node"}},"spec":{"containers":[{"env":[{"name":"HOST_IP","valueFrom":{"fieldRef":{"fieldPath":"status.hostIP"}}},{"name":"POD_IP","valueFrom":{"fieldRef":{"fieldPath":"status.podIP"}}},{"name":"POD_SUBNET","value":"10.244.0.0/16"},{"name":"CONTROL_PLANE_ENDPOINT","value":"sd-g3-clean-control-plane:6443"}],"image":"docker.io/kindest/kindnetd:v20260820-69b56db7","name":"kindnet-cni","resources":{"requests":{"cpu":"100m","memory":"50Mi"}},"securityContext":{"capabilities":{"add":["NET_RAW","NET_ADMIN"]},"privileged":false},"volumeMounts":[{"mountPath":"/etc/cni/net.d","name":"cni-cfg"},{"mountPath":"/run/xtables.lock","name":"xtables-lock"},{"mountPath":"/lib/modules","name":"lib-modules","readOnly":true},{"mountPath":"/var/run/nri","name":"nri-plugin"}]}],"hostNetwork":true,"nodeSelector":{"kubernetes.io/os":"linux"},"priorityClassName":"system-node-critical","serviceAccountName":"kindnet","tolerations":[{"operator":"Exists"}],"volumes":[{"hostPath":{"path":"/etc/cni/net.d"},"name":"cni-cfg"},{"hostPath":{"path":"/run/xtables.lock","type":"FileOrCreate"},"name":"xtables-lock"},{"hostPath":{"path":"/lib/modules"},"name":"lib-modules"},{"hostPath":{"path":"/var/run/nri"},"name":"nri-plugin"}]}}}}:kind
namekindnetR 
kubectl-createUpdate˝Ã◊ŸR1
kube-controller-managerUpdateÖÕ◊Ÿ"status2‡

apps/v1	DaemonSetkube-system"
kube-proxy*$581053e3-5a51-4457-a3c0-1716614a2a6f2ï	{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"labels":{"k8s-app":"kube-proxy"},"name":"kube-proxy","namespace":"kube-system"},"spec":{"selector":{"matchLabels":{"k8s-app":"kube-proxy"}},"template":{"metadata":{"labels":{"k8s-app":"kube-proxy"}},"spec":{"containers":[{"command":["/usr/local/bin/kube-proxy","--config=/var/lib/kube-proxy/config.conf","--hostname-override=$(NODE_NAME)"],"env":[{"name":"NODE_NAME","valueFrom":{"fieldRef":{"fieldPath":"spec.nodeName"}}}],"image":"registry.k8s.io/kube-proxy:v1.37.0","name":"kube-proxy","securityContext":{"privileged":true},"volumeMounts":[{"mountPath":"/var/lib/kube-proxy","name":"kube-proxy"},{"mountPath":"/run/xtables.lock","name":"xtables-lock"},{"mountPath":"/lib/modules","name":"lib-modules","readOnly":true}]}],"hostNetwork":true,"nodeSelector":{"kubernetes.io/os":"linux"},"priorityClassName":"system-node-critical","serviceAccountName":"kube-proxy","tolerations":[{"operator":"Exists"}],"volumes":[{"configMap":{"name":"kube-proxy"},"name":"kube-proxy"},{"hostPath":{"path":"/run/xtables.lock","type":"FileOrCreate"},"name":"xtables-lock"},{"hostPath":{"path":"/lib/modules"},"name":"lib-modules"}]}}}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊ŸR1
kube-controller-managerUpdateÑÕ◊Ÿ"status2ß
apps/v1
Deploymentkube-system"coredns*$f6374f05-82b2-4dd0-9a76-a128350855f22ﬁ{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"labels":{"k8s-app":"kube-dns"},"name":"coredns","namespace":"kube-system"},"spec":{"replicas":2,"selector":{"matchLabels":{"k8s-app":"kube-dns"}},"strategy":{"rollingUpdate":{"maxSurge":"25%","maxUnavailable":1},"type":"RollingUpdate"},"template":{"metadata":{"labels":{"k8s-app":"kube-dns"}},"spec":{"affinity":{"podAntiAffinity":{"preferredDuringSchedulingIgnoredDuringExecution":[{"podAffinityTerm":{"labelSelector":{"matchExpressions":[{"key":"k8s-app","operator":"In","values":["kube-dns"]}]},"topologyKey":"kubernetes.io/hostname"},"weight":100}]}},"containers":[{"args":["-conf","/etc/coredns/Corefile"],"image":"registry.k8s.io/coredns/coredns:v1.14.6","livenessProbe":{"failureThreshold":5,"httpGet":{"path":"/health","port":"liveness-probe"},"initialDelaySeconds":60,"timeoutSeconds":5},"name":"coredns","ports":[{"containerPort":53,"name":"dns","protocol":"UDP"},{"containerPort":53,"name":"dns-tcp"},{"containerPort":9153,"name":"metrics"},{"containerPort":8080,"name":"liveness-probe"},{"containerPort":8181,"name":"readiness-probe"}],"readinessProbe":{"httpGet":{"path":"/ready","port":"readiness-probe"}},"resources":{"limits":{"memory":"170Mi"},"requests":{"cpu":"100m","memory":"70Mi"}},"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"add":["NET_BIND_SERVICE"],"drop":["ALL"]},"readOnlyRootFilesystem":true},"volumeMounts":[{"mountPath":"/etc/coredns","name":"config-volume","readOnly":true}]}],"dnsPolicy":"Default","nodeSelector":{"kubernetes.io/os":"linux"},"priorityClassName":"system-cluster-critical","serviceAccountName":"coredns","tolerations":[{"key":"CriticalAddonsOnly","operator":"Exists"},{"effect":"NoSchedule","key":"node-role.kubernetes.io/control-plane"}],"volumes":[{"configMap":{"items":[{"key":"Corefile","path":"Corefile"}],"name":"coredns"},"name":"config-volume"}]}}}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊ŸR1
kube-controller-managerUpdateêÕ◊Ÿ"status2Á

apps/v1
Deploymentlocal-path-storage"local-path-provisioner*$dfd79ef5-3646-4eab-a974-73a287de0f532Ú{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"local-path-provisioner","namespace":"local-path-storage"},"spec":{"selector":{"matchLabels":{"app":"local-path-provisioner"}},"template":{"metadata":{"labels":{"app":"local-path-provisioner"}},"spec":{"containers":[{"command":["local-path-provisioner","--debug","start","--helper-image","docker.io/kindest/local-path-helper:v20260131-7181c60a","--config","/etc/config/config.json"],"env":[{"name":"POD_NAMESPACE","valueFrom":{"fieldRef":{"fieldPath":"metadata.namespace"}}},{"name":"CONFIG_MOUNT_PATH","value":"/etc/config/"}],"image":"docker.io/kindest/local-path-provisioner:v20260820-69b56db7","name":"local-path-provisioner","volumeMounts":[{"mountPath":"/etc/config/","name":"config-volume"}]}],"nodeSelector":{"kubernetes.io/os":"linux"},"serviceAccountName":"local-path-provisioner-service-account","tolerations":[{"effect":"NoSchedule","key":"node-role.kubernetes.io/control-plane","operator":"Equal"},{"effect":"NoSchedule","key":"node-role.kubernetes.io/master","operator":"Equal"}],"volumes":[{"configMap":{"name":"local-path-config"},"name":"config-volume"}]}}}}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdate˝Ã◊ŸR1
kube-controller-managerUpdateèÕ◊Ÿ"status2ƒ
apps/v1
Deploymentshop"web*$2ff36a7e-d299-4ace-99df-a386267cdd0d2ó{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"shop"},"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"}},"spec":{"containers":[{"image":"nginx:1.27","name":"web","ports":[{"containerPort":80}]}]}}}}:R+
kubectl-client-side-applyUpdateèÕ◊ŸR1
kube-controller-managerUpdateîÕ◊Ÿ"status2†
rbac.authorization.k8s.io/v1ClusterRole"kindnet*$93611239-9d38-43fb-82cb-648fe4847b002Ü{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"kindnet"},"rules":[{"apiGroups":["policy"],"resourceNames":["kindnet"],"resources":["podsecuritypolicies"],"verbs":["use"]},{"apiGroups":[""],"resources":["nodes","pods","namespaces"],"verbs":["list","watch"]},{"apiGroups":["networking.k8s.io"],"resources":["networkpolicies"],"verbs":["list","watch"]}]}:kind
namekindnetR 
kubectl-createUpdate˝Ã◊Ÿ2÷
rbac.authorization.k8s.io/v1ClusterRole"kubeadm:get-nodes*$c967d77b-afd2-443f-89b7-07134d62baca2≠{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"kubeadm:get-nodes"},"rules":[{"apiGroups":[""],"resources":["nodes"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2Ê
rbac.authorization.k8s.io/v1ClusterRole"local-path-provisioner-role*$a607b5b7-8fa4-4fce-9c8a-8f34ce0c843f2ô{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"local-path-provisioner-role"},"rules":[{"apiGroups":[""],"resources":["nodes","persistentvolumeclaims","configmaps","pods","pods/log"],"verbs":["get","list","watch"]},{"apiGroups":[""],"resources":["persistentvolumes"],"verbs":["get","list","watch","create","patch","update","delete"]},{"apiGroups":[""],"resources":["events"],"verbs":["create","patch"]},{"apiGroups":["storage.k8s.io"],"resources":["storageclasses"],"verbs":["get","list","watch"]}]}:-kind#
namelocal-path-provisioner-roleR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2◊
rbac.authorization.k8s.io/v1ClusterRole"system:coredns*$81ca333b-56b5-4260-8152-5bc0511d053d2±{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"system:coredns"},"rules":[{"apiGroups":[""],"resources":["endpoints","services","pods","namespaces"],"verbs":["list","watch"]},{"apiGroups":["discovery.k8s.io"],"resources":["endpointslices"],"verbs":["list","watch"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2≥
rbac.authorization.k8s.io/v1ClusterRoleBinding"kindnet*$4a37fad5-9260-46a0-a3fa-fc03963996832í{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kindnet"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"kindnet"},"subjects":[{"kind":"ServiceAccount","name":"kindnet","namespace":"kube-system"}]}:kind
namekindnetR 
kubectl-createUpdate˝Ã◊Ÿ2î
rbac.authorization.k8s.io/v1ClusterRoleBinding" kubeadm:apiserver-kubelet-client*$d769f046-157e-41fe-823a-8bab3ac5fe8e2’{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:apiserver-kubelet-client"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:kubelet-api-admin"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"User","name":"kube-apiserver-kubelet-client"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2Ô
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:cluster-admins*$e6dfcd7e-4c13-4db5-95c3-1e7097191f4e2∫{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:cluster-admins"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"cluster-admin"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"kubeadm:cluster-admins"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˘Ã◊Ÿ2Ç
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:get-nodes*$caf0c188-1c45-4fed-8fd5-4a1d20619a432“{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:get-nodes"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"kubeadm:get-nodes"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2ô
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:kubelet-bootstrap*$a603690a-bc07-44bb-bf9c-8e13f633f6132·{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:kubelet-bootstrap"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:node-bootstrapper"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2”
rbac.authorization.k8s.io/v1ClusterRoleBinding""kubeadm:node-autoapprove-bootstrap*$608e21d5-cfc3-4ebe-b2e5-466897652aea2í{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:node-autoapprove-bootstrap"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:certificates.k8s.io:certificatesigningrequests:nodeclient"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2 
rbac.authorization.k8s.io/v1ClusterRoleBinding"-kubeadm:node-autoapprove-certificate-rotation*$637c385c-714b-4356-a321-1c9db7c81d272˛{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:node-autoapprove-certificate-rotation"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:certificates.k8s.io:certificatesigningrequests:selfnodeclient"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:nodes"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2·
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:node-proxier*$946364aa-60f0-4db7-b8d1-170765f767f72Æ{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:node-proxier"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:node-proxier"},"subjects":[{"kind":"ServiceAccount","name":"kube-proxy","namespace":"kube-system"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊Ÿ2¥
rbac.authorization.k8s.io/v1ClusterRoleBinding"local-path-provisioner-bind*$0329c170-a89e-4434-8e47-b2688e98c65c2‡{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"local-path-provisioner-bind"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"local-path-provisioner-role"},"subjects":[{"kind":"ServiceAccount","name":"local-path-provisioner-service-account","namespace":"local-path-storage"}]}:-kind#
namelocal-path-provisioner-bindR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2Õ
rbac.authorization.k8s.io/v1ClusterRoleBinding"system:coredns*$6f662d09-1b41-42d0-b024-c14e80286b792†{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"system:coredns"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:coredns"},"subjects":[{"kind":"ServiceAccount","name":"coredns","namespace":"kube-system"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊Ÿ2ª
rbac.authorization.k8s.io/v1Rolekube-public"$kubeadm:bootstrap-signer-clusterinfo*$ca1d46d1-1455-4d21-94f6-82a88ecd3e202˘{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kubeadm:bootstrap-signer-clusterinfo","namespace":"kube-public"},"rules":[{"apiGroups":[""],"resourceNames":["cluster-info"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2Ö
rbac.authorization.k8s.io/v1Rolekube-system"
kube-proxy*$054e3606-de96-4ff0-8794-bdaf1dd231642›{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kube-proxy","namespace":"kube-system"},"rules":[{"apiGroups":[""],"resourceNames":["kube-proxy"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊Ÿ2°
rbac.authorization.k8s.io/v1Rolekube-system"kubeadm:kubelet-config*$4782f6ab-289d-46aa-ab27-60600119ca162Ì{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kubeadm:kubelet-config","namespace":"kube-system"},"rules":[{"apiGroups":[""],"resourceNames":["kubelet-config"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2≠
rbac.authorization.k8s.io/v1Rolekube-system"kubeadm:nodes-kubeadm-config*$8138b0b9-6e70-4318-b142-011ec1a5e6652Û{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kubeadm:nodes-kubeadm-config","namespace":"kube-system"},"rules":[{"apiGroups":[""],"resourceNames":["kubeadm-config"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2ÿ
rbac.authorization.k8s.io/v1Rolelocal-path-storage"local-path-provisioner-role*$72cbe66e-ce73-4161-bfc3-1ea5b65ed9582Ç{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"local-path-provisioner-role","namespace":"local-path-storage"},"rules":[{"apiGroups":[""],"resources":["pods"],"verbs":["get","list","watch","create","patch","update","delete"]}]}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2≠
rbac.authorization.k8s.io/v1RoleBindingkube-public"$kubeadm:bootstrap-signer-clusterinfo*$9aebaa98-ce6c-444f-bfe1-2c734dfaa9d22‰{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kubeadm:bootstrap-signer-clusterinfo","namespace":"kube-public"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kubeadm:bootstrap-signer-clusterinfo"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"User","name":"system:anonymous"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2ˇ
rbac.authorization.k8s.io/v1RoleBindingkube-system"
kube-proxy*$948ab9e6-7fe7-48db-9d09-8da817e7e0472–{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kube-proxy","namespace":"kube-system"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kube-proxy"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate¸Ã◊Ÿ2Ò
rbac.authorization.k8s.io/v1RoleBindingkube-system"kubeadm:kubelet-config*$981192cf-fbb2-4c78-87f3-c2eeed705ac32∂{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kubeadm:kubelet-config","namespace":"kube-system"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kubeadm:kubelet-config"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:nodes"},{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2É
rbac.authorization.k8s.io/v1RoleBindingkube-system"kubeadm:nodes-kubeadm-config*$f02f2405-216b-4c95-8caf-5341ba35d6682¬{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kubeadm:nodes-kubeadm-config","namespace":"kube-system"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kubeadm:nodes-kubeadm-config"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"},{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:nodes"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdate˚Ã◊Ÿ2–
rbac.authorization.k8s.io/v1RoleBindinglocal-path-storage"local-path-provisioner-bind*$1ef76c6d-ccfe-4b98-8a1a-2e532c2789172Û{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"local-path-provisioner-bind","namespace":"local-path-storage"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"local-path-provisioner-role"},"subjects":[{"kind":"ServiceAccount","name":"local-path-provisioner-service-account","namespace":"local-path-storage"}]}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ2ä
storage.k8s.io/v1StorageClass"standard*$8ac1f100-d2ca-48d3-b629-272ddd9e08542Ì{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"annotations":{"storageclass.kubernetes.io/is-default-class":"true"},"name":"standard"},"provisioner":"rancher.io/local-path","volumeBindingMode":"WaitForFirstConsumer"}:kind
namestandardR+
kubectl-client-side-applyUpdate˝Ã◊Ÿ:}GENERATED_SKIPPEDd39 objects generated by kube-controller-manager (its controllers' ServiceAccounts) were not exported(':|GENERATED_SKIPPEDc1 object generated by kube-controller-manager (the API server's serving CA bundle) was not exported(:eGENERATED_SKIPPEDL1 object generated by node bootstrapping (bootstrap tokens) was not exported(:hGENERATED_SKIPPEDO22 objects generated by the API server (built-in APIServices) were not exported(:kGENERATED_SKIPPEDR2 objects generated by the API server (built-in PriorityClasses) were not exported(:uGENERATED_SKIPPED\19 objects generated by the API server (default API priority and fairness) were not exported(:bGENERATED_SKIPPEDH141 objects generated by the API server (default RBAC) were not exported(ç:sGENERATED_SKIPPEDZ1 object generated by the API server (extension-apiserver-authentication) was not exported(:fGENERATED_SKIPPEDM1 object generated by the API server (legacy token tracking) was not exported(:hGENERATED_SKIPPEDO1 object generated by the API server (the default ServiceCIDR) was not exported(:wGENERATED_SKIPPED^1 object generated by the API server (the kubernetes Service's EndpointSlice) was not exported(:gGENERATED_SKIPPEDN1 object generated by the API server (the kubernetes Service) was not exported(:ÇGENERATED_SKIPPEDi3 objects generated by the endpoints controller (Endpoints of Services with a selector) were not exported(:uGENERATED_SKIPPED\6 objects generated by the root CA publisher (kube-root-ca.crt ConfigMaps) were not exported(:zGENERATED_SKIPPEDa6 objects generated by the service account controller (default ServiceAccounts) were not exported(:–PLATFORM¡kind, high confidence; from API server on this machine (127.0.0.1), context name kind-sd-g3-clean (kind's format), node provider IDs kind://, objects written by field manager kubeadm, ConfigMap kube-system/kubeadm-config (built with kubeadm), DaemonSet kube-system/kindnet, RBAC named kubeadm: (kubeadm's bootstrap roles)B◊*3"
linux/arm64*
v1.37.0:6B
24558576KiHnX2ü

localR
10.244.0.0/1610.96.0.0/16"172.18.0.8/32"nodes*kindnet:iptablesBipv4pn-
cluster.local
10.96.0.10/etc/resolv.conf"A
standardrancher.io/local-path*Delete2WaitForFirstConsumer*F
cnikindnetv20260820-69b56db7""apps/DaemonSet kube-system/kindnet*<
dnscorednsv1.14.6"#apps/Deployment kube-system/coredns*H

kube-proxy
kube-proxyv1.37.0"%apps/DaemonSet kube-system/kube-proxy*p
storagelocal-path-provisionerv20260820-69b56db7"9apps/Deployment local-path-storage/local-path-provisioner2>
DNS upstream /etc/resolv.confConfigMap kube-system/coredns2,
IP family ipv4Service default/kubernetes2*
cloud localthe platform classification2>
cluster DNS address 10.96.0.10Service kube-system/kube-dns2=
cluster domain cluster.localConfigMap kube-system/coredns2D
cni kindnet v20260820-69b56db7"apps/DaemonSet kube-system/kindnet2:
dns coredns v1.14.6#apps/Deployment kube-system/coredns2F
kube-proxy kube-proxy v1.37.0%apps/DaemonSet kube-system/kube-proxy2<
kube-proxy mode iptables ConfigMap kube-system/kube-proxy26
most pods per node 110the nodes (allocatable pods)2E
#node addresses within 172.18.0.8/32the nodes (internal addresses)2.
node pod range /24the nodes (spec.podCIDR)2@
$node pod ranges within 10.244.0.0/24the nodes (spec.podCIDR)2=
pod network 10.244.0.0/16 ConfigMap kube-system/kube-proxy2?
pod network 10.244.0.0/16"apps/DaemonSet kube-system/kindnet2H
service network 10.96.0.0/16(networking.k8s.io/ServiceCIDR kubernetes2@
"service network includes 10.96.0.1Service default/kubernetes2n
1storage local-path-provisioner v20260820-69b56db79apps/Deployment local-path-storage/local-path-provisionerJú
cluster2	ConfigMap2	Endpoints2
LimitRange2	Namespace2PersistentVolumeClaim2PersistentVolume2Pod2PodTemplate2ReplicationController2ResourceQuota2Secret2ServiceAccount2	Service27
admissionregistration.k8s.ioMutatingAdmissionPolicy2>
admissionregistration.k8s.ioMutatingAdmissionPolicyBinding2<
admissionregistration.k8s.ioMutatingWebhookConfiguration29
admissionregistration.k8s.ioValidatingAdmissionPolicy2@
admissionregistration.k8s.io ValidatingAdmissionPolicyBinding2>
admissionregistration.k8s.ioValidatingWebhookConfiguration20
apiextensions.k8s.ioCustomResourceDefinition2$
apiregistration.k8s.io
APIService2
appsControllerRevision2
apps	DaemonSet2
apps
Deployment2
apps
ReplicaSet2
appsStatefulSet2&
autoscalingHorizontalPodAutoscaler2
batchCronJob2
batchJob2)
certificates.k8s.ioClusterTrustBundle2,
certificates.k8s.ioPodCertificateRequest2!
discovery.k8s.ioEndpointSlice2*
flowcontrol.apiserver.k8s.io
FlowSchema2:
flowcontrol.apiserver.k8s.ioPriorityLevelConfiguration2!
networking.k8s.ioIngressClass2
networking.k8s.ioIngress2"
networking.k8s.ioNetworkPolicy2 
networking.k8s.ioServiceCIDR2
node.k8s.ioRuntimeClass2
policyPodDisruptionBudget2/
rbac.authorization.k8s.ioClusterRoleBinding2(
rbac.authorization.k8s.ioClusterRole2(
rbac.authorization.k8s.ioRoleBinding2!
rbac.authorization.k8s.ioRole2
resource.k8s.ioDeviceClass2"
resource.k8s.ioDeviceTaintRule2 
resource.k8s.ioResourceClaim2(
resource.k8s.ioResourceClaimTemplate2"
scheduling.k8s.ioPriorityClass2
storage.k8s.io	CSIDriver2
storage.k8s.ioStorageClass2'
storage.k8s.ioVolumeAttributesClass22
storagemigration.k8s.ioStorageVersionMigration:ComponentStatus:	Event:Node:2
certificates.k8s.ioCertificateSigningRequest:
coordination.k8s.ioLease:
events.k8s.ioEvent: 
networking.k8s.io	IPAddress:"
resource.k8s.ioResourceSlice:
storage.k8s.ioCSINode:&
storage.k8s.ioCSIStorageCapacity:$
storage.k8s.ioVolumeAttachmentBb
Pod


appsControllerRevision

apps
ReplicaSet
#
discovery.k8s.ioEndpointSlice