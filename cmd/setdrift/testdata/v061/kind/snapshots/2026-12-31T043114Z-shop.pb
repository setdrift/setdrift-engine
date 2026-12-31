
setdrift.snapshot.v1alpha1 4d1be2d59529375ac0a138f3b1285a3bíµ◊Ÿ∏´û“"É
shopv1.37.0kind*Î
kindlocalself-managed*high2high:=

kubeconfig&API server on this machine (127.0.0.1)"local(:I

kubeconfig,context name kind-sd-g3-v061 (kind's format)kind"local(:0
nodenode provider IDs kind://kind"local(
:N
object9ConfigMap kube-system/kubeadm-config (built with kubeadm)kubeadm(:6
objectDaemonSet kube-system/kindnetkind"local(*
setdrift-cliv0.6.12Ã
v1	ConfigMapkube-public"cluster-info*$c0cb12fd-d294-4d98-a3f5-17ce190c58db2å{"apiVersion":"v1","data":{"kubeconfig":"apiVersion: v1\nclusters:\n- cluster:\n    certificate-authority-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCk1JSURCVENDQWUyZ0F3SUJBZ0lJWFd3V0RZZ2pqSDB3RFFZSktvWklodmNOQVFFTEJRQXdGVEVUTUJFR0ExVUUKQXhNS2EzVmlaWEp1WlhSbGN6QWVGdzB5TmpFeU16RXdOREkxTXpKYUZ3MHpOakV5TWpnd05ETXdNekphTUJVeApFekFSQmdOVkJBTVRDbXQxWW1WeWJtVjBaWE13Z2dFaU1BMEdDU3FHU0liM0RRRUJBUVVBQTRJQkR3QXdnZ0VLCkFvSUJBUURVclBmNGNBZ1pVVk5IWVhRd2FKR0pVMlI1Sld4MGhDcElhYTBRYmFjOWkyZ0tkcHcrUmFvdDRMNGkKQi9xVUZQanlBRzdUMEtOY0kzU2RxbmYvc2d5d0p5bWw1SzM1cHJUVTR4NFpoVGlJeit5VzFNY25NNGtxc0RDcwp0L0E0U2dmaFNNZTh4bHlDRDQvM3JJS0I1WjRZOXVDNHNaK0dlMDR4a1ZzQ0lyVXpTKzNZbXRtR0pPS2VLVzAvCksxOHJYTGMwekJXN1V2SG9YcnhVTkZzc2VvbS9KZUlxb1BJYjFaNmNOU3N5YUFXWWdGbHZiWkd4TFEzSWVpRXYKZnZnMkY5NkU0cHdVcWo1TFpLbHRVQXBwV0tneXRvRE4vZkNoek9HYU9xaTJwcU1TK2JyR01kc0ZGd0pSczlpYgo5VkcwQjZPN3E3dm92YTFsRnRJemVyQXFqa3lUQWdNQkFBR2pXVEJYTUE0R0ExVWREd0VCL3dRRUF3SUNwREFQCkJnTlZIUk1CQWY4RUJUQURBUUgvTUIwR0ExVWREZ1FXQkJTSTBONEZLWlVld0YzcURnajdKVGdQZHpEb1p6QVYKQmdOVkhSRUVEakFNZ2dwcmRXSmxjbTVsZEdWek1BMEdDU3FHU0liM0RRRUJDd1VBQTRJQkFRQjNRYmVYeGFjbApjQ1JPS3FnU1kxR0tmYkhPZldiN0IvTXJHS0hVaU90UGNIUGtTczJqTjhQcnJCMzBEaFV3WGdTdFdySTZMSmh6CkVSSWJ4M1RrUHdzQ1BwVk1wUlR2OW8yWlNZS2RodE9sTDdPSVVrcGRDdWIxTUxMU3czdGxmSktPbTl6SHl2djEKME9pQ3FuQlpST1h5NmdKTktiSHRyeHNzcHE1dllaT1lWMjRVWTFiN0FKWjY4SVRoN2lmRnI5WG9tcmZsSkI3RwpIWk1GMFFjLzNsenlpY2JRWXJlSDJFSnpwZ3J6dThXcFRqQllmem5YWTFqUVArbk8wdnJQU2lmTHFjMFJvRzNLCmMyeU0veE1yVmlvdGtMOHBOQjZBNXBrMm1lQ3dpMGhBanJJRVRvVzJJaGpha2FONWFablIxSFFFc0p4WWVXUkgKMVUvWWVQeFZXcEViCi0tLS0tRU5EIENFUlRJRklDQVRFLS0tLS0K\n    server: https://sd-g3-v061-control-plane:6443\n  name: \"\"\ncontexts: null\ncurrent-context: \"\"\nkind: Config\nusers: null\n"},"kind":"ConfigMap","metadata":{"name":"cluster-info","namespace":"kube-public"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊ŸR)
kube-controller-managerUpdateˆ¥◊Ÿ2¿
v1	ConfigMapkube-system"coredns*$ca53ff52-76c4-4766-9430-45d4b09efdab2∞{"apiVersion":"v1","data":{"Corefile":".:53 {\n    errors\n    health {\n       lameduck 5s\n    }\n    ready\n    kubernetes cluster.local in-addr.arpa ip6.arpa {\n       pods insecure\n       fallthrough in-addr.arpa ip6.arpa\n       ttl 30\n    }\n    prometheus :9153\n    forward . /etc/resolv.conf {\n       max_concurrent 1000\n    }\n    cache 30 {\n       disable success cluster.local\n       disable denial cluster.local\n    }\n    loop\n    reload\n    loadbalance\n}\n"},"kind":"ConfigMap","metadata":{"name":"coredns","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2ï
v1	ConfigMapkube-system"
kube-proxy*$27c28dfa-7939-408c-afa5-6792cf69a4932Ç{"apiVersion":"v1","data":{"config.conf":"apiVersion: kubeproxy.config.k8s.io/v1alpha1\nbindAddress: 0.0.0.0\nbindAddressHardFail: false\nclientConnection:\n  acceptContentTypes: \"\"\n  burst: 0\n  contentType: \"\"\n  kubeconfig: /var/lib/kube-proxy/kubeconfig.conf\n  qps: 0\nclusterCIDR: 10.244.0.0/16\nconfigSyncPeriod: 0s\nconntrack:\n  maxPerCore: 0\n  min: null\n  tcpBeLiberal: false\n  tcpCloseWaitTimeout: null\n  tcpEstablishedTimeout: null\n  udpStreamTimeout: 0s\n  udpTimeout: 0s\ndetectLocal:\n  bridgeInterface: \"\"\n  interfaceNamePrefix: \"\"\ndetectLocalMode: \"\"\nenableProfiling: false\nhealthzBindAddress: \"\"\nhostnameOverride: \"\"\niptables:\n  localhostNodePorts: null\n  masqueradeAll: false\n  masqueradeBit: null\n  minSyncPeriod: 1s\n  syncPeriod: 0s\nipvs:\n  excludeCIDRs: null\n  minSyncPeriod: 0s\n  scheduler: \"\"\n  strictARP: false\n  syncPeriod: 0s\n  tcpFinTimeout: 0s\n  tcpTimeout: 0s\n  udpTimeout: 0s\nkind: KubeProxyConfiguration\nlogging:\n  flushFrequency: 0\n  options:\n    json:\n      infoBufferSize: \"0\"\n    text:\n      infoBufferSize: \"0\"\n  verbosity: 0\nmetricsBindAddress: \"\"\nmode: iptables\nnftables:\n  masqueradeAll: false\n  masqueradeBit: null\n  minSyncPeriod: 0s\n  syncPeriod: 0s\nnodePortAddresses: null\noomScoreAdj: null\nportRange: \"\"\nshowHiddenMetricsForVersion: \"\"\nwinkernel:\n  enableDSR: false\n  forwardHealthCheckVip: false\n  networkName: \"\"\n  rootHnsEndpointName: \"\"\n  sourceVip: \"\"","kubeconfig.conf":"apiVersion: v1\nkind: Config\nclusters:\n- cluster:\n    certificate-authority: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt\n    server: https://sd-g3-v061-control-plane:6443\n  name: default\ncontexts:\n- context:\n    cluster: default\n    namespace: default\n    user: default\n  name: default\ncurrent-context: default\nusers:\n- name: default\n  user:\n    tokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token"},"kind":"ConfigMap","metadata":{"labels":{"app":"kube-proxy"},"name":"kube-proxy","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2Å
v1	ConfigMapkube-system"kubeadm-config*$9065bd86-ead9-4375-b7ee-0b1035a051622Í{"apiVersion":"v1","data":{"ClusterConfiguration":"apiServer:\n  certSANs:\n  - localhost\n  - 127.0.0.1\n  extraArgs:\n  - name: runtime-config\n    value: \"\"\napiVersion: kubeadm.k8s.io/v1beta4\ncaCertificateValidityPeriod: 87600h0m0s\ncertificateValidityPeriod: 8760h0m0s\ncertificatesDir: /etc/kubernetes/pki\nclusterName: sd-g3-v061\ncontrolPlaneEndpoint: sd-g3-v061-control-plane:6443\ncontrollerManager:\n  extraArgs:\n  - name: enable-hostpath-provisioner\n    value: \"true\"\ndns: {}\nencryptionAlgorithm: RSA-2048\netcd:\n  local:\n    dataDir: /var/lib/etcd\nimageRepository: registry.k8s.io\nkind: ClusterConfiguration\nkubernetesVersion: v1.37.0\nnetworking:\n  dnsDomain: cluster.local\n  podSubnet: 10.244.0.0/16\n  serviceSubnet: 10.96.0.0/16\nproxy: {}\nscheduler: {}\n"},"kind":"ConfigMap","metadata":{"name":"kubeadm-config","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2¢
v1	ConfigMapkube-system"kubelet-config*$bf846298-41b5-415a-a80b-11cc956bcae92ã{"apiVersion":"v1","data":{"kubelet":"apiVersion: kubelet.config.k8s.io/v1beta1\nauthentication:\n  anonymous:\n    enabled: false\n  webhook:\n    cacheTTL: 0s\n    enabled: true\n  x509:\n    clientCAFile: /etc/kubernetes/pki/ca.crt\nauthorization:\n  mode: Webhook\n  webhook:\n    cacheAuthorizedTTL: 0s\n    cacheUnauthorizedTTL: 0s\ncgroupDriver: systemd\ncgroupRoot: /kubelet\nclusterDNS:\n- 10.96.0.10\nclusterDomain: cluster.local\ncontainerRuntimeEndpoint: \"\"\ncpuManagerReconcilePeriod: 0s\ncrashLoopBackOff: {}\nevictionHard:\n  imagefs.available: 0%\n  nodefs.available: 0%\n  nodefs.inodesFree: 0%\nevictionPressureTransitionPeriod: 0s\nfailSwapOn: false\nfileCheckFrequency: 0s\nhealthzBindAddress: 127.0.0.1\nhealthzPort: 10248\nhttpCheckFrequency: 0s\nimageGCHighThresholdPercent: 100\nimageMaximumGCAge: 0s\nimageMinimumGCAge: 0s\nkind: KubeletConfiguration\nlogging:\n  flushFrequency: 0\n  options:\n    json:\n      infoBufferSize: \"0\"\n    text:\n      infoBufferSize: \"0\"\n  verbosity: 0\nmemorySwap: {}\nnodeStatusReportFrequency: 0s\nnodeStatusUpdateFrequency: 0s\nrotateCertificates: true\nruntimeRequestTimeout: 0s\nshutdownGracePeriod: 0s\nshutdownGracePeriodCriticalPods: 0s\nstaticPodPath: /etc/kubernetes/manifests\nstreamingConnectionIdleTimeout: 0s\nsyncFrequency: 0s\nvolumeStatsAggPeriod: 0s\n"},"kind":"ConfigMap","metadata":{"name":"kubelet-config","namespace":"kube-system"}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2Î
v1	ConfigMaplocal-path-storage"local-path-config*$838ea03a-0bae-4dd3-b4ff-39724bad36092¥{"apiVersion":"v1","data":{"config.json":"{\n        \"nodePathMap\":[\n        {\n                \"node\":\"DEFAULT_PATH_FOR_NON_LISTED_NODES\",\n                \"paths\":[\"/var/local-path-provisioner\"]\n        }\n        ]\n}","helperPod.yaml":"apiVersion: v1\nkind: Pod\nmetadata:\n  name: helper-pod\nspec:\n  priorityClassName: system-node-critical\n  tolerations:\n    - operator: Exists\n      effect: NoSchedule\n    - operator: Exists\n      effect: NoExecute\n  containers:\n  - name: helper-pod\n    image: docker.io/kindest/local-path-helper:v20260131-7181c60a\n    imagePullPolicy: IfNotPresent","setup":"#!/bin/sh\nset -eu\nmkdir -m 0777 -p \"$VOL_DIR\"","teardown":"#!/bin/sh\nset -eu\nrm -rf \"$VOL_DIR\""},"kind":"ConfigMap","metadata":{"name":"local-path-config","namespace":"local-path-storage"}}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2§
v1	ConfigMapshop"escaped*$f2feb74e-3840-4599-9e98-770a36b445ed2¨{"apiVersion":"v1","data":{"app.json":"{\"cfg\": \"\\u0070assword=PLANTEDFPLANTEDFPLANTEDFPLANTEDF\"}"},"kind":"ConfigMap","metadata":{"name":"escaped","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2«
v1	ConfigMapshop"json-in-string*$7c1ca058-639e-4b78-a7f7-793f612b338e2»{"apiVersion":"v1","data":{"config.json":"{\"settings\": \"{\\\"password\\\": \\\"PLANTEDGPLANTEDGPLANTEDGPLANTEDG\\\"}\"}"},"kind":"ConfigMap","metadata":{"name":"json-in-string","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2´
v1	ConfigMapshop"neutral*$0eec834c-2474-412d-ad90-188c47432b452≥{"apiVersion":"v1","data":{"settings.ini":"[app]\ngreeting = PLANTEDAPLANTEDAPLANTEDAPLANTEDA\nport = 8080\n"},"kind":"ConfigMap","metadata":{"name":"neutral","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2Ø
v1	ConfigMapshop"neutral-base64*$9be0b7f7-218f-4499-bc91-515b1873a8262∞{"apiVersion":"v1","data":{"app.cfg":"PLANTEDDPLANTEDDPLANTEDDPLANTEDDPLANTEDDPLANTEDDPLANTEDDPLAN"},"kind":"ConfigMap","metadata":{"name":"neutral-base64","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2Ï
v1	ConfigMapshop"neutral-cert*$27999505-0bc5-4987-9105-9954d8fa75752Ô{"apiVersion":"v1","data":{"app.conf":"-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIUQ\n-----END CERTIFICATE-----\ngreeting = PLANTEDEPLANTEDEPLANTEDEPLANTEDE\n"},"kind":"ConfigMap","metadata":{"name":"neutral-cert","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2∞
v1	ConfigMapshop"neutral-escaped*$1731cb84-ad25-4b8e-822a-e3484e928d3e2∞{"apiVersion":"v1","data":{"app.json":"{\"greeting\": \"\\u0058PLANTEDBPLANTEDBPLANTEDBPLANTED\"}"},"kind":"ConfigMap","metadata":{"name":"neutral-escaped","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2√
v1	ConfigMapshop"neutral-json*$b9f395cd-130a-4854-b14f-f28b9c9638102∆{"apiVersion":"v1","data":{"config.json":"{\"settings\": \"{\\\"greeting\\\": \\\"PLANTEDCPLANTEDCPLANTEDCPLANTEDC\\\"}\"}"},"kind":"ConfigMap","metadata":{"name":"neutral-json","namespace":"shop"}}:R+
kubectl-client-side-applyUpdateäµ◊Ÿ2Ã
v1	Namespace"default*$fc223371-8985-4fa1-b0ec-83b6938a80692D{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"default"}}:$
kubernetes
	namespacedefaultR 
kube-apiserverUpdateÎ¥◊Ÿ2‰
v1	Namespace"kube-node-lease*$ca40af2f-8449-477f-a18f-01920a26795b2L{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-node-lease"}}:,
kubernetes
	namespacekube-node-leaseR 
kube-apiserverUpdateÎ¥◊Ÿ2ÿ
v1	Namespace"kube-public*$158d5a99-de72-4cb1-bd92-344cb321ee452H{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-public"}}:(
kubernetes
	namespacekube-publicR 
kube-apiserverUpdateÎ¥◊Ÿ2ÿ
v1	Namespace"kube-system*$e4614279-8f9c-417c-9f94-2662de2266b82H{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"kube-system"}}:(
kubernetes
	namespacekube-systemR 
kube-apiserverUpdateÎ¥◊Ÿ2Ì
v1	Namespace"local-path-storage*$decf13cf-7971-4956-8afe-daec753988242O{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"local-path-storage"}}:$kind
namelocal-path-storageR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2§
v1	Namespace"shop*$ba9477c3-9fcf-4d83-aa6d-ae6ec18a074e2A{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shop"}}:R 
kubectl-createUpdateäµ◊Ÿ2∑
v1Servicekube-system"kube-dns*$e718eac9-fc52-4d62-829d-d74b3c64b2672®{"apiVersion":"v1","kind":"Service","metadata":{"annotations":{"prometheus.io/port":"9153","prometheus.io/scrape":"true"},"labels":{"k8s-app":"kube-dns","kubernetes.io/cluster-service":"true","kubernetes.io/name":"CoreDNS"},"name":"kube-dns","namespace":"kube-system"},"spec":{"ports":[{"name":"dns","port":53,"protocol":"UDP"},{"name":"dns-tcp","port":53},{"name":"metrics","port":9153}],"selector":{"k8s-app":"kube-dns"}}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2Ó
v1ServiceAccountkube-system"bootstrap-signer*$fd75eb53-1351-4266-a698-01ccf52907642l{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"bootstrap-signer","namespace":"kube-system"}}:%kubeadm
namebootstrap-signer2”
v1ServiceAccountkube-system"coredns*$66f8668f-4023-402e-81a2-78a9aad3235d2c{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"coredns","namespace":"kube-system"}}:kubeadm
namecoredns2–
v1ServiceAccountkube-system"kindnet*$597fb5c5-8202-4c4b-b38e-4eb65a3d1ed52c{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"kindnet","namespace":"kube-system"}}:kind
namekindnet2‹
v1ServiceAccountkube-system"
kube-proxy*$0d343099-85a5-479f-b880-304c05ee8e272f{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"kube-proxy","namespace":"kube-system"}}:kubeadm
name
kube-proxy2⁄
v1ServiceAccountlocal-path-storage"&local-path-provisioner-service-account*$b4f7af60-cb7a-4386-9565-87b37738d6fe2â{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"local-path-provisioner-service-account","namespace":"local-path-storage"}}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2ø
apiextensions.k8s.io/v1CustomResourceDefinition"widgets.acme.io*$b3e64e6a-08df-49ee-ae41-a58aa237e6e42˜{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"annotations":{"acme.io/cfg":"password=PLANTEDHPLANTEDHPLANTEDHPLANTEDH"},"name":"widgets.acme.io"},"spec":{"conversion":{"strategy":"None"},"group":"acme.io","names":{"kind":"Widget","listKind":"WidgetList","plural":"widgets","singular":"widget"},"scope":"Namespaced","versions":[{"name":"v1","schema":{"openAPIV3Schema":{"type":"object","x-kubernetes-preserve-unknown-fields":true}},"served":true,"storage":true}]}}:R(
kube-apiserverUpdateäµ◊Ÿ"statusR+
kubectl-client-side-applyUpdateäµ◊Ÿ2√
apps/v1	DaemonSetkube-system"kindnet*$73b28c49-3414-4212-98ea-a07f950aac402Ä{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"labels":{"app":"kindnet","k8s-app":"kindnet","tier":"node"},"name":"kindnet","namespace":"kube-system"},"spec":{"selector":{"matchLabels":{"app":"kindnet"}},"template":{"metadata":{"labels":{"app":"kindnet","k8s-app":"kindnet","tier":"node"}},"spec":{"containers":[{"env":[{"name":"HOST_IP","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"status.hostIP"}}},{"name":"POD_IP","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"status.podIP"}}},{"name":"POD_SUBNET","value":"10.244.0.0/16"},{"name":"CONTROL_PLANE_ENDPOINT","value":"sd-g3-v061-control-plane:6443"}],"image":"docker.io/kindest/kindnetd:v20260820-69b56db7","name":"kindnet-cni","resources":{"requests":{"cpu":"100m","memory":"50Mi"}},"securityContext":{"capabilities":{"add":["NET_RAW","NET_ADMIN"]},"privileged":false},"volumeMounts":[{"mountPath":"/etc/cni/net.d","name":"cni-cfg"},{"mountPath":"/run/xtables.lock","name":"xtables-lock"},{"mountPath":"/lib/modules","name":"lib-modules","readOnly":true},{"mountPath":"/var/run/nri","name":"nri-plugin"}]}],"hostNetwork":true,"nodeSelector":{"kubernetes.io/os":"linux"},"priorityClassName":"system-node-critical","serviceAccountName":"kindnet","tolerations":[{"operator":"Exists"}],"volumes":[{"hostPath":{"path":"/etc/cni/net.d"},"name":"cni-cfg"},{"hostPath":{"path":"/run/xtables.lock","type":"FileOrCreate"},"name":"xtables-lock"},{"hostPath":{"path":"/lib/modules"},"name":"lib-modules"},{"hostPath":{"path":"/var/run/nri"},"name":"nri-plugin"}]}}}}:kind
namekindnetR 
kubectl-createUpdateÔ¥◊ŸR1
kube-controller-managerUpdate˜¥◊Ÿ"status2Ú

apps/v1	DaemonSetkube-system"
kube-proxy*$e5e47538-0a7b-4277-9702-addaeb20d0f12ß	{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"labels":{"k8s-app":"kube-proxy"},"name":"kube-proxy","namespace":"kube-system"},"spec":{"selector":{"matchLabels":{"k8s-app":"kube-proxy"}},"template":{"metadata":{"labels":{"k8s-app":"kube-proxy"}},"spec":{"containers":[{"command":["/usr/local/bin/kube-proxy","--config=/var/lib/kube-proxy/config.conf","--hostname-override=$(NODE_NAME)"],"env":[{"name":"NODE_NAME","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"spec.nodeName"}}}],"image":"registry.k8s.io/kube-proxy:v1.37.0","name":"kube-proxy","securityContext":{"privileged":true},"volumeMounts":[{"mountPath":"/var/lib/kube-proxy","name":"kube-proxy"},{"mountPath":"/run/xtables.lock","name":"xtables-lock"},{"mountPath":"/lib/modules","name":"lib-modules","readOnly":true}]}],"hostNetwork":true,"nodeSelector":{"kubernetes.io/os":"linux"},"priorityClassName":"system-node-critical","serviceAccountName":"kube-proxy","tolerations":[{"operator":"Exists"}],"volumes":[{"configMap":{"name":"kube-proxy"},"name":"kube-proxy"},{"hostPath":{"path":"/run/xtables.lock","type":"FileOrCreate"},"name":"xtables-lock"},{"hostPath":{"path":"/lib/modules"},"name":"lib-modules"}]}}}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊ŸR1
kube-controller-managerUpdate˜¥◊Ÿ"status2ß
apps/v1
Deploymentkube-system"coredns*$8956f4b8-05cb-4fee-a7c3-ef2bd48641e12ﬁ{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"labels":{"k8s-app":"kube-dns"},"name":"coredns","namespace":"kube-system"},"spec":{"replicas":2,"selector":{"matchLabels":{"k8s-app":"kube-dns"}},"strategy":{"rollingUpdate":{"maxSurge":"25%","maxUnavailable":1},"type":"RollingUpdate"},"template":{"metadata":{"labels":{"k8s-app":"kube-dns"}},"spec":{"affinity":{"podAntiAffinity":{"preferredDuringSchedulingIgnoredDuringExecution":[{"podAffinityTerm":{"labelSelector":{"matchExpressions":[{"key":"k8s-app","operator":"In","values":["kube-dns"]}]},"topologyKey":"kubernetes.io/hostname"},"weight":100}]}},"containers":[{"args":["-conf","/etc/coredns/Corefile"],"image":"registry.k8s.io/coredns/coredns:v1.14.6","livenessProbe":{"failureThreshold":5,"httpGet":{"path":"/health","port":"liveness-probe"},"initialDelaySeconds":60,"timeoutSeconds":5},"name":"coredns","ports":[{"containerPort":53,"name":"dns","protocol":"UDP"},{"containerPort":53,"name":"dns-tcp"},{"containerPort":9153,"name":"metrics"},{"containerPort":8080,"name":"liveness-probe"},{"containerPort":8181,"name":"readiness-probe"}],"readinessProbe":{"httpGet":{"path":"/ready","port":"readiness-probe"}},"resources":{"limits":{"memory":"170Mi"},"requests":{"cpu":"100m","memory":"70Mi"}},"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"add":["NET_BIND_SERVICE"],"drop":["ALL"]},"readOnlyRootFilesystem":true},"volumeMounts":[{"mountPath":"/etc/coredns","name":"config-volume","readOnly":true}]}],"dnsPolicy":"Default","nodeSelector":{"kubernetes.io/os":"linux"},"priorityClassName":"system-cluster-critical","serviceAccountName":"coredns","tolerations":[{"key":"CriticalAddonsOnly","operator":"Exists"},{"effect":"NoSchedule","key":"node-role.kubernetes.io/control-plane"}],"volumes":[{"configMap":{"items":[{"key":"Corefile","path":"Corefile"}],"name":"coredns"},"name":"config-volume"}]}}}}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊ŸR1
kube-controller-managerUpdateÇµ◊Ÿ"status2˘

apps/v1
Deploymentlocal-path-storage"local-path-provisioner*$7cf409e0-47b9-45e5-80b5-eca27a175fd32Ñ	{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"local-path-provisioner","namespace":"local-path-storage"},"spec":{"selector":{"matchLabels":{"app":"local-path-provisioner"}},"template":{"metadata":{"labels":{"app":"local-path-provisioner"}},"spec":{"containers":[{"command":["local-path-provisioner","--debug","start","--helper-image","docker.io/kindest/local-path-helper:v20260131-7181c60a","--config","/etc/config/config.json"],"env":[{"name":"POD_NAMESPACE","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.namespace"}}},{"name":"CONFIG_MOUNT_PATH","value":"/etc/config/"}],"image":"docker.io/kindest/local-path-provisioner:v20260820-69b56db7","name":"local-path-provisioner","volumeMounts":[{"mountPath":"/etc/config/","name":"config-volume"}]}],"nodeSelector":{"kubernetes.io/os":"linux"},"serviceAccountName":"local-path-provisioner-service-account","tolerations":[{"effect":"NoSchedule","key":"node-role.kubernetes.io/control-plane","operator":"Equal"},{"effect":"NoSchedule","key":"node-role.kubernetes.io/master","operator":"Equal"}],"volumes":[{"configMap":{"name":"local-path-config"},"name":"config-volume"}]}}}}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdateÔ¥◊ŸR1
kube-controller-managerUpdateÇµ◊Ÿ"status2†
rbac.authorization.k8s.io/v1ClusterRole"kindnet*$a1cc5f9f-a9cb-40a4-8284-b9138ca4c1c32Ü{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"kindnet"},"rules":[{"apiGroups":["policy"],"resourceNames":["kindnet"],"resources":["podsecuritypolicies"],"verbs":["use"]},{"apiGroups":[""],"resources":["nodes","pods","namespaces"],"verbs":["list","watch"]},{"apiGroups":["networking.k8s.io"],"resources":["networkpolicies"],"verbs":["list","watch"]}]}:kind
namekindnetR 
kubectl-createUpdateÓ¥◊Ÿ2÷
rbac.authorization.k8s.io/v1ClusterRole"kubeadm:get-nodes*$54de9bfc-3365-4ce1-ad6b-4e6e858fdf2f2≠{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"kubeadm:get-nodes"},"rules":[{"apiGroups":[""],"resources":["nodes"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2Ê
rbac.authorization.k8s.io/v1ClusterRole"local-path-provisioner-role*$8ec97f4a-b062-4d7a-a63c-74c74d98da9d2ô{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"local-path-provisioner-role"},"rules":[{"apiGroups":[""],"resources":["nodes","persistentvolumeclaims","configmaps","pods","pods/log"],"verbs":["get","list","watch"]},{"apiGroups":[""],"resources":["persistentvolumes"],"verbs":["get","list","watch","create","patch","update","delete"]},{"apiGroups":[""],"resources":["events"],"verbs":["create","patch"]},{"apiGroups":["storage.k8s.io"],"resources":["storageclasses"],"verbs":["get","list","watch"]}]}:-kind#
namelocal-path-provisioner-roleR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2◊
rbac.authorization.k8s.io/v1ClusterRole"system:coredns*$a4444efb-4aa8-458e-a955-3078debced932±{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"system:coredns"},"rules":[{"apiGroups":[""],"resources":["endpoints","services","pods","namespaces"],"verbs":["list","watch"]},{"apiGroups":["discovery.k8s.io"],"resources":["endpointslices"],"verbs":["list","watch"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2≥
rbac.authorization.k8s.io/v1ClusterRoleBinding"kindnet*$d0b787f2-0f3d-4009-b0af-c2117f471b9d2í{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kindnet"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"kindnet"},"subjects":[{"kind":"ServiceAccount","name":"kindnet","namespace":"kube-system"}]}:kind
namekindnetR 
kubectl-createUpdateÓ¥◊Ÿ2î
rbac.authorization.k8s.io/v1ClusterRoleBinding" kubeadm:apiserver-kubelet-client*$910de7d5-4bab-4083-9fad-d5dc8db80cac2’{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:apiserver-kubelet-client"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:kubelet-api-admin"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"User","name":"kube-apiserver-kubelet-client"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2Ô
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:cluster-admins*$52ff4a96-ea2b-45a5-8ff1-e35d579e8e2b2∫{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:cluster-admins"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"cluster-admin"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"kubeadm:cluster-admins"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÎ¥◊Ÿ2Ç
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:get-nodes*$53a46002-766c-47e7-84cb-c0a077d852de2“{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:get-nodes"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"kubeadm:get-nodes"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2ô
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:kubelet-bootstrap*$a5cc4208-8f73-4069-9339-961e4ba7a20a2·{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:kubelet-bootstrap"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:node-bootstrapper"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2”
rbac.authorization.k8s.io/v1ClusterRoleBinding""kubeadm:node-autoapprove-bootstrap*$8d4f7364-cad5-4c37-a8e7-776357d920892í{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:node-autoapprove-bootstrap"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:certificates.k8s.io:certificatesigningrequests:nodeclient"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2 
rbac.authorization.k8s.io/v1ClusterRoleBinding"-kubeadm:node-autoapprove-certificate-rotation*$a35d122c-d74e-4884-99be-21a653744b6a2˛{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:node-autoapprove-certificate-rotation"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:certificates.k8s.io:certificatesigningrequests:selfnodeclient"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:nodes"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2·
rbac.authorization.k8s.io/v1ClusterRoleBinding"kubeadm:node-proxier*$8246fdc1-41f6-449f-b0b4-6a037e3946322Æ{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"kubeadm:node-proxier"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:node-proxier"},"subjects":[{"kind":"ServiceAccount","name":"kube-proxy","namespace":"kube-system"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÓ¥◊Ÿ2¥
rbac.authorization.k8s.io/v1ClusterRoleBinding"local-path-provisioner-bind*$1c1edd3d-7641-4e4f-9b82-db62dbbc36562‡{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"local-path-provisioner-bind"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"local-path-provisioner-role"},"subjects":[{"kind":"ServiceAccount","name":"local-path-provisioner-service-account","namespace":"local-path-storage"}]}:-kind#
namelocal-path-provisioner-bindR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2Õ
rbac.authorization.k8s.io/v1ClusterRoleBinding"system:coredns*$ad8e5131-a6c5-4000-98c9-fc93572b56f72†{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"system:coredns"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"system:coredns"},"subjects":[{"kind":"ServiceAccount","name":"coredns","namespace":"kube-system"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2ª
rbac.authorization.k8s.io/v1Rolekube-public"$kubeadm:bootstrap-signer-clusterinfo*$60d858af-d0e5-4483-9c26-dae9642d9dd72˘{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kubeadm:bootstrap-signer-clusterinfo","namespace":"kube-public"},"rules":[{"apiGroups":[""],"resourceNames":["cluster-info"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2Ö
rbac.authorization.k8s.io/v1Rolekube-system"
kube-proxy*$f0080512-0bcc-47a8-b839-5a5a652848cc2›{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kube-proxy","namespace":"kube-system"},"rules":[{"apiGroups":[""],"resourceNames":["kube-proxy"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÓ¥◊Ÿ2°
rbac.authorization.k8s.io/v1Rolekube-system"kubeadm:kubelet-config*$d409630a-9033-4d90-affe-7679e4f0230f2Ì{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kubeadm:kubelet-config","namespace":"kube-system"},"rules":[{"apiGroups":[""],"resourceNames":["kubelet-config"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2≠
rbac.authorization.k8s.io/v1Rolekube-system"kubeadm:nodes-kubeadm-config*$72d8f203-f6d1-49aa-b5a5-f0182a836e6a2Û{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"kubeadm:nodes-kubeadm-config","namespace":"kube-system"},"rules":[{"apiGroups":[""],"resourceNames":["kubeadm-config"],"resources":["configmaps"],"verbs":["get"]}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2ÿ
rbac.authorization.k8s.io/v1Rolelocal-path-storage"local-path-provisioner-role*$4c097d7d-e960-4d31-9e0a-8cc4fc7341042Ç{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"Role","metadata":{"name":"local-path-provisioner-role","namespace":"local-path-storage"},"rules":[{"apiGroups":[""],"resources":["pods"],"verbs":["get","list","watch","create","patch","update","delete"]}]}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2≠
rbac.authorization.k8s.io/v1RoleBindingkube-public"$kubeadm:bootstrap-signer-clusterinfo*$29e987db-1fca-4ab5-9c95-a32239dca35f2‰{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kubeadm:bootstrap-signer-clusterinfo","namespace":"kube-public"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kubeadm:bootstrap-signer-clusterinfo"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"User","name":"system:anonymous"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2ˇ
rbac.authorization.k8s.io/v1RoleBindingkube-system"
kube-proxy*$71e672d4-39e1-4c96-b73d-4d2eba733aaf2–{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kube-proxy","namespace":"kube-system"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kube-proxy"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÓ¥◊Ÿ2Ò
rbac.authorization.k8s.io/v1RoleBindingkube-system"kubeadm:kubelet-config*$78e96531-8995-409d-8d52-9183fb1030022∂{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kubeadm:kubelet-config","namespace":"kube-system"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kubeadm:kubelet-config"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:nodes"},{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2É
rbac.authorization.k8s.io/v1RoleBindingkube-system"kubeadm:nodes-kubeadm-config*$72241692-10d1-4ea6-ac11-e3a47d68db372¬{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"kubeadm:nodes-kubeadm-config","namespace":"kube-system"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"kubeadm:nodes-kubeadm-config"},"subjects":[{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:bootstrappers:kubeadm:default-node-token"},{"apiGroup":"rbac.authorization.k8s.io","kind":"Group","name":"system:nodes"}]}:%kubeadm
managedFieldskubeadmR
kubeadmUpdateÌ¥◊Ÿ2–
rbac.authorization.k8s.io/v1RoleBindinglocal-path-storage"local-path-provisioner-bind*$6e78df89-8a5e-4896-ae93-8fd50c4424af2Û{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"RoleBinding","metadata":{"name":"local-path-provisioner-bind","namespace":"local-path-storage"},"roleRef":{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"local-path-provisioner-role"},"subjects":[{"kind":"ServiceAccount","name":"local-path-provisioner-service-account","namespace":"local-path-storage"}]}:)kind
	namespacelocal-path-storageR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ2ä
storage.k8s.io/v1StorageClass"standard*$fbec62f8-66cc-41f2-b630-eb0578ea2bb02Ì{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"annotations":{"storageclass.kubernetes.io/is-default-class":"true"},"name":"standard"},"provisioner":"rancher.io/local-path","volumeBindingMode":"WaitForFirstConsumer"}:kind
namestandardR+
kubectl-client-side-applyUpdateÔ¥◊Ÿ:{GENERATED_SKIPPEDd39 objects generated by kube-controller-manager (its controllers' ServiceAccounts) were not exported:zGENERATED_SKIPPEDc1 object generated by kube-controller-manager (the API server's serving CA bundle) was not exported:cGENERATED_SKIPPEDL1 object generated by node bootstrapping (bootstrap tokens) was not exported:fGENERATED_SKIPPEDO23 objects generated by the API server (built-in APIServices) were not exported:iGENERATED_SKIPPEDR2 objects generated by the API server (built-in PriorityClasses) were not exported:sGENERATED_SKIPPED\19 objects generated by the API server (default API priority and fairness) were not exported:_GENERATED_SKIPPEDH141 objects generated by the API server (default RBAC) were not exported:qGENERATED_SKIPPEDZ1 object generated by the API server (extension-apiserver-authentication) was not exported:dGENERATED_SKIPPEDM1 object generated by the API server (legacy token tracking) was not exported:fGENERATED_SKIPPEDO1 object generated by the API server (the default ServiceCIDR) was not exported:uGENERATED_SKIPPED^1 object generated by the API server (the kubernetes Service's EndpointSlice) was not exported:eGENERATED_SKIPPEDN1 object generated by the API server (the kubernetes Service) was not exported:ÄGENERATED_SKIPPEDi2 objects generated by the endpoints controller (Endpoints of Services with a selector) were not exported:sGENERATED_SKIPPED\6 objects generated by the root CA publisher (kube-root-ca.crt ConfigMaps) were not exported:xGENERATED_SKIPPEDa6 objects generated by the service account controller (default ServiceAccounts) were not exported:ÙPLATFORMÂkind, high confidence; from API server on this machine (127.0.0.1), context name kind-sd-g3-v061 (kind's format), node provider IDs kind://, ConfigMap kube-system/kubeadm-config (built with kubeadm), DaemonSet kube-system/kindnetBÜ*:6B
24558576KiHn2Ó

localR
10.244.0.0/1610.96.0.0/16"172.18.0.9/32"nodes*kindnet:iptablesBipv4pn-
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
cluster domain cluster.local$ConfigMap kube-system/kubeadm-config2D
cni kindnet v20260820-69b56db7"apps/DaemonSet kube-system/kindnet2:
dns coredns v1.14.6#apps/Deployment kube-system/coredns2F
kube-proxy kube-proxy v1.37.0%apps/DaemonSet kube-system/kube-proxy2<
kube-proxy mode iptables ConfigMap kube-system/kube-proxy26
most pods per node 110the nodes (allocatable pods)2E
#node addresses within 172.18.0.9/32the nodes (internal addresses)2.
node pod range /24the nodes (spec.podCIDR)2@
$node pod ranges within 10.244.0.0/24the nodes (spec.podCIDR)2=
pod network 10.244.0.0/16 ConfigMap kube-system/kube-proxy2A
pod network 10.244.0.0/16$ConfigMap kube-system/kubeadm-config2?
pod network 10.244.0.0/16"apps/DaemonSet kube-system/kindnet2D
service network 10.96.0.0/16$ConfigMap kube-system/kubeadm-config2H
service network 10.96.0.0/16(networking.k8s.io/ServiceCIDR kubernetes2@
"service network includes 10.96.0.1Service default/kubernetes2n
1storage local-path-provisioner v20260820-69b56db79apps/Deployment local-path-storage/local-path-provisionerJ	
cluster