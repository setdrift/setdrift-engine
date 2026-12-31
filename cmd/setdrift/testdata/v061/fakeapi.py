# a tiny fake Kubernetes API server for one v0.6.1 export run, every value in it fake
# each planted value is kept here as its PLANTED marker, as in the exports, v061Planted in oldfiles_test.go holds the values
# fakeapi.py <port> <log>: serves a ConfigMap and fails the Services list with an error quoting a token, for cluster/
# fakeapi.py <port> <log> aks|eks|gke: serves a node of that cloud, and a ServiceAccount and Deployment with its workload identity annotations holding credentials, for aks/, eks/ and gke/
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
TOKEN = "PLANTEDIPLANTEDIPLANTEDIPLANTEDIPLAN"  # fake
log = open(sys.argv[2], "w")
def status(code, msg):
    return code, {"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":msg,"reason":"InternalError","code":code}
PLAT = sys.argv[3] if len(sys.argv) > 3 else ""
AKS = PLAT != ""
ESC = "\\u0070assword=PLANTEDFPLANTEDFPLANTEDFPLANTEDF"
JIS = json.dumps({"settings": json.dumps({"password": "PLANTEDGPLANTEDGPLANTEDGPLANTEDG"})})
def node(name, labels, provider):
    return [{"apiVersion":"v1","kind":"Node","metadata":{"name":name,"uid":"x1","resourceVersion":"1","labels":dict(labels, **{"kubernetes.io/os":"linux"})},
      "spec":{"providerID":provider},
      "status":{"nodeInfo":{"kubeletVersion":"v1.30.0","osImage":"Ubuntu 22.04.4 LTS","containerRuntimeVersion":"containerd://1.7.15-1"}}}]
# per cloud: the node, the ServiceAccount's annotations, the JSON in a string in one of them, and the pod template's annotation that holds the escaped value
CLOUDS = {
  "aks": (node("aks-nodepool1-00000000-vmss000000", {"kubernetes.azure.com/cluster":"MC_acme_shop_eastus","kubernetes.azure.com/agentpool":"nodepool1","kubernetes.azure.com/role":"agent",
      "topology.kubernetes.io/region":"eastus","node.kubernetes.io/instance-type":"Standard_D2s_v3"},
      "azure:///subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/mc_acme_shop_eastus/providers/Microsoft.Compute/virtualMachineScaleSets/aks-nodepool1-00000000-vmss/virtualMachines/0"),
    {"azure.workload.identity/client-id":"00000000-0000-0000-0000-000000000001","azure.workload.identity/service-account-token-expiration":JIS},
    {"azure.workload.identity/use":"true"}, "azure.workload.identity/service-account-token-expiration"),
  "eks": (node("ip-10-0-1-10.ec2.internal", {"eks.amazonaws.com/nodegroup":"default","eks.amazonaws.com/nodegroup-image":"ami-00000000000000000",
      "topology.kubernetes.io/region":"us-east-1","topology.kubernetes.io/zone":"us-east-1a","node.kubernetes.io/instance-type":"m5.large"},
      "aws:///us-east-1a/i-00000000000000000"),
    {"eks.amazonaws.com/role-arn":"arn:aws:iam::000000000000:role/shop-orders","eks.amazonaws.com/token-expiration":JIS},
    {}, "eks.amazonaws.com/skip-containers"),
  "gke": (node("gke-shop-default-pool-00000000-0000", {"cloud.google.com/gke-nodepool":"default-pool","cloud.google.com/gke-os-distribution":"cos",
      "topology.kubernetes.io/region":"us-central1","topology.kubernetes.io/zone":"us-central1-a","node.kubernetes.io/instance-type":"e2-standard-2"},
      "gce://my-project/us-central1-a/gke-shop-default-pool-00000000-0000"),
    {"iam.gke.io/gcp-service-account":"orders@my-project.iam.gserviceaccount.com","iam.gke.io/credential-config":JIS},
    {}, "iam.gke.io/token-expiration"),
}
NODES, SA_ANN, POD_LABELS, POD_KEY = CLOUDS.get(PLAT, ([], {}, {}, ""))
SAS = [{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"orders","namespace":"shop","uid":"s1","resourceVersion":"1","annotations":SA_ANN}}]
DEPS = [{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"orders","namespace":"shop","uid":"d1","resourceVersion":"1","generation":1},
  "spec":{"replicas":1,"selector":{"matchLabels":{"app":"orders"}},"template":{"metadata":{"labels":dict({"app":"orders"}, **POD_LABELS),
    "annotations":{POD_KEY:ESC}},"spec":{"serviceAccountName":"orders","containers":[{"name":"app","image":"acme/shop:1.0"}]}}},
  "status":{"replicas":1,"readyReplicas":1,"observedGeneration":1}}]
# a StorageClass of the cloud's CSI driver with the JSON in a string as a parameter, what target-profile and translate read
DRIVERS = {"aks":"disk.csi.azure.com","eks":"ebs.csi.aws.com","gke":"pd.csi.storage.gke.io"}
SCS = [{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"name":"fast","uid":"c1","resourceVersion":"1"},
  "provisioner":DRIVERS.get(PLAT,""),"parameters":{"acme.io/settings":JIS},"reclaimPolicy":"Delete","volumeBindingMode":"WaitForFirstConsumer"}]
CMS = [{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"app","namespace":"shop","uid":"u1","resourceVersion":"1"},"data":{"mode":"blue"}}]
NS = [{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"shop","uid":"n1","resourceVersion":"1"}}]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def reply(self, code, body):
        b = json.dumps(body).encode()
        self.send_response(code); self.send_header("Content-Type","application/json"); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0); body = json.loads(self.rfile.read(n) or b"{}")
        log.write("POST %s\n" % self.path); log.flush()
        if "selfsubjectaccessreviews" in self.path or "selfsubjectrulesreviews" in self.path:
            body.setdefault("status", {})["allowed"] = True
            if "rules" in self.path:
                body["status"] = {"resourceRules":[{"verbs":["*"],"apiGroups":["*"],"resources":["*"]}],"nonResourceRules":[]}
            return self.reply(201, body)
        return self.reply(*status(404, "not found"))
    def do_GET(self):
        p = self.path.split("?")[0]
        log.write("GET %s\n" % self.path); log.flush()
        if p == "/version":
            return self.reply(200, {"major":"1","minor":"30","gitVersion":"v1.30.0"})
        if p == "/api":
            return self.reply(200, {"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[]})
        if p == "/apis":
            groups = [{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1","version":"v1"}},
                      {"name":"storage.k8s.io","versions":[{"groupVersion":"storage.k8s.io/v1","version":"v1"}],"preferredVersion":{"groupVersion":"storage.k8s.io/v1","version":"v1"}}] if AKS else []
            return self.reply(200, {"kind":"APIGroupList","apiVersion":"v1","groups":groups})
        if AKS and p == "/apis/apps/v1":
            return self.reply(200, {"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","singularName":"deployment","namespaced":True,"kind":"Deployment","verbs":["get","list","watch"]}]})
        if AKS and p == "/apis/storage.k8s.io/v1":
            return self.reply(200, {"kind":"APIResourceList","groupVersion":"storage.k8s.io/v1","resources":[{"name":"storageclasses","singularName":"storageclass","namespaced":False,"kind":"StorageClass","verbs":["get","list","watch"]}]})
        if AKS and p == "/apis/storage.k8s.io/v1/storageclasses":
            return self.reply(200, {"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","metadata":{"resourceVersion":"1"},"items":SCS})
        if AKS and p in ("/apis/apps/v1/deployments", "/apis/apps/v1/namespaces/shop/deployments"):
            return self.reply(200, {"kind":"DeploymentList","apiVersion":"apps/v1","metadata":{"resourceVersion":"1"},"items":DEPS})
        if AKS and p in ("/api/v1/serviceaccounts", "/api/v1/namespaces/shop/serviceaccounts"):
            return self.reply(200, {"kind":"ServiceAccountList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":SAS})
        if AKS and p == "/api/v1/nodes":
            return self.reply(200, {"kind":"NodeList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":NODES})
        if p == "/api/v1":
            res = [
              {"name":"configmaps","singularName":"configmap","namespaced":True,"kind":"ConfigMap","verbs":["get","list","watch"]},
              {"name":"services","singularName":"service","namespaced":True,"kind":"Service","verbs":["get","list","watch"]},
              {"name":"namespaces","singularName":"namespace","namespaced":False,"kind":"Namespace","verbs":["get","list","watch"]},
            ]
            if AKS:
                res += [{"name":"serviceaccounts","singularName":"serviceaccount","namespaced":True,"kind":"ServiceAccount","verbs":["get","list","watch"]},
                        {"name":"nodes","singularName":"node","namespaced":False,"kind":"Node","verbs":["get","list","watch"]}]
            return self.reply(200, {"kind":"APIResourceList","groupVersion":"v1","resources":res})
        if p in ("/api/v1/configmaps", "/api/v1/namespaces/shop/configmaps"):
            return self.reply(200, {"kind":"ConfigMapList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":CMS})
        if p == "/api/v1/namespaces":
            return self.reply(200, {"kind":"NamespaceList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":NS})
        if p == "/api/v1/namespaces/shop":
            return self.reply(200, NS[0])
        if AKS and p in ("/api/v1/services", "/api/v1/namespaces/shop/services"):
            return self.reply(200, {"kind":"ServiceList","apiVersion":"v1","metadata":{"resourceVersion":"1"},"items":[]})
        if p in ("/api/v1/services", "/api/v1/namespaces/shop/services"):
            return self.reply(*status(500, "Internal error occurred: authorizer webhook rejected bearer token %s for this request" % TOKEN))
        return self.reply(*status(404, "the server could not find the requested resource"))
HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
