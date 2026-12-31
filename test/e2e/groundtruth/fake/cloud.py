# stands in for az, aws, gcloud, dig and curl in a fake ground-truth run, see fake.sh, so the whole harness runs on kind and no call leaves the host
# each answer is built from the Services and Ingresses of the run on the kind cluster standing in for that cloud, as the cloud's controller would,
# and the controller mode writes the address each one would get, so every probe, the sweep and the guard read something shaped like the real answer
# what it answers is only a shape for the harness to read, never evidence: a case judged on a fake run proves the harness runs, not the rule
# every call is logged in GT_FAKE_LOG, and a call it doesnt know fails, logged as unhandled, so a new cloud call shows up instead of passing
#
#   cloud.py az|aws|gcloud|dig|curl <arguments>   answers as that CLI
#   cloud.py controller                            writes load balancer addresses on the kind clusters until it is stopped, and plants the
#                                                  objects of planted_objects, the values fake.sh made for the run read on stdin as JSON

import base64
import hashlib
import json
import os
import subprocess
import sys
import time

SUB = "00000000-0000-0000-0000-00000000fa4e"
# the planted values, made fresh for each run by fake.sh, at least 12 random characters each, and read by the controller on stdin, never from env:
# FAKE_SECRET is planted in every namespace of the run, so fake.sh can check no capture or log of the run ever holds it,
# FAKE_PLAIN is a secret no rule can tell from a word, letters only, only the run's own Secret says it is one,
# FAKE_SPLIT one the Pod's log splits across lines, and FAKE_SEEN one the run never hands the redactor, which the log shows once as a password,
# so only a rule finds it there, and again later, where only the redactor's memory of it hides it
FAKE_SECRET = FAKE_PLAIN = FAKE_SPLIT = FAKE_SEEN = FAKE_B64 = FAKE_PEM = ""
ACCOUNT = "000000000000"


def log(line):
    path = os.environ.get("GT_FAKE_LOG")
    if path:
        with open(path, "a") as f:
            f.write("%s %s\n" % (time.strftime("%H:%M:%S"), line))


def h(s, n):
    return hashlib.sha256(s.encode()).hexdigest()[:n]


def kubeconfig(cloud):
    return os.environ.get("GT_KUBECONFIG_%s_FIXTURE" % cloud.upper(), "")


def kube(cloud, *args):
    kc = kubeconfig(cloud)
    if not kc:
        return None
    out = subprocess.run(["kubectl", "--kubeconfig", kc, "--request-timeout=30s"] + list(args), capture_output=True, text=True)
    if out.returncode != 0:
        raise RuntimeError("kubectl %s: %s" % (" ".join(args), out.stderr.strip()))
    return out.stdout


def objects(cloud):
    """the run's load balancer Services and Ingresses on the cloud's kind cluster"""
    out = kube(cloud, "get", "services,ingresses", "-A", "-o", "json")
    if out is None:
        return []
    items = []
    for o in json.loads(out)["items"]:
        if not o["metadata"]["namespace"].startswith("sd-gt-"):
            continue
        if o["kind"] == "Service" and o["spec"].get("type") != "LoadBalancer":
            continue
        items.append(o)
    return items


def ann(o, key, default=""):
    return (o["metadata"].get("annotations") or {}).get(key, default)


def stack(o):
    return "%s/%s" % (o["metadata"]["namespace"], o["metadata"]["name"])


def lbname(uid):
    return ("a" + uid.replace("-", ""))[:32]


def internal(cloud, o):
    """whether the fake cloud builds this object internal, the one choice it makes from what the object asks"""
    if cloud == "aws":
        if o["kind"] == "Ingress":
            return ann(o, "alb.ingress.kubernetes.io/scheme", "internal") == "internal"
        return ann(o, "service.beta.kubernetes.io/aws-load-balancer-scheme") == "internal" or ann(o, "service.beta.kubernetes.io/aws-load-balancer-internal").lower() in ("true", "0.0.0.0/0")
    if cloud == "azure":
        return ann(o, "service.beta.kubernetes.io/azure-load-balancer-internal").lower() == "true"
    return ann(o, "networking.gke.io/load-balancer-type").lower() == "internal" or ann(o, "cloud.google.com/load-balancer-type").lower() == "internal"


def address(cloud, o):
    n = int(h(o["metadata"]["uid"], 4), 16)
    if internal(cloud, o):
        return "10.%d.%d.%d" % (n % 200 + 1, n // 256 % 250 + 1, n % 250 + 2)
    first = {"aws": 3, "azure": 20, "gcp": 34}[cloud]
    return "%d.%d.%d.%d" % (first, n % 250 + 1, n // 256 % 250 + 1, n % 250 + 2)


def aws_name(o):
    kind = "app" if o["kind"] == "Ingress" else "net"
    return kind, "k8s-%s" % h(stack(o), 8), h(o["metadata"]["uid"], 16)


def aws_arn(o):
    kind, name, tail = aws_name(o)
    return "arn:aws:elasticloadbalancing:us-east-2:%s:loadbalancer/%s/%s/%s" % (ACCOUNT, kind, name, tail)


def aws_host(o):
    _, name, tail = aws_name(o)
    host = "%s-%s.elb.us-east-2.amazonaws.com" % (name, tail)
    return ("internal-" + host) if internal("aws", o) else host


def ingress_status(cloud, o):
    if cloud == "aws":
        return [{"hostname": aws_host(o)}]
    return [{"ip": address(cloud, o)}]


def set_values(vals):
    """sets the planted values, and FAKE_PEM, a made-up private key, its body the planted secret in base64 and as is, so a key kept whole or in part is found"""
    global FAKE_SECRET, FAKE_PLAIN, FAKE_SPLIT, FAKE_SEEN, FAKE_B64, FAKE_PEM
    FAKE_SECRET, FAKE_PLAIN, FAKE_SPLIT, FAKE_SEEN = vals["secret"], vals["plain"], vals["split"], vals["seen"]
    for v in (FAKE_SECRET, FAKE_PLAIN, FAKE_SPLIT, FAKE_SEEN):
        if len(v) < 12:
            raise SystemExit("a planted value is under 12 characters")
    FAKE_B64 = base64.b64encode(FAKE_SECRET.encode()).decode()
    FAKE_PEM = "-----BEGIN PRIVATE KEY-----\nMIIEv%s\nQ%s\n-----END PRIVATE KEY-----\n" % (FAKE_B64, FAKE_SECRET)


def planted_objects(ns):
    """the objects plant puts in a namespace, FAKE_SECRET in every shape a capture reads: under a secret-like key and a neutral one,
    base64 in a Secret's data, in a multi-line block, in a ConfigMap, as a PEM, in a Pod's env, which describe shows, and in its log lines,
    and FAKE_PLAIN, FAKE_SPLIT and FAKE_SEEN only in a Secret, under neutral keys and in a block, which the Pod's log shows in every shape a log
    holds one: an env dump, the block, base64 once and twice, hex, URL-encoded, ANSI-colored, in markdown with punctuation after it, split across a
    backslash's line break, which --timestamps prefixes, and across two lines with none, in YAML documents and JSON lines, so no spec or export of
    the run ever holds them, and FAKE_SEEN as a password first and then plain, later in the log"""
    meta = {"name": "shop-planted", "namespace": ns}
    shell = (r'echo "starting with greeting $GREETING"; printf %s "$GREETING" | base64; printf "%s" "$KEY"; '
             r'env; cat /etc/shop/banner; printf %s "$MOTD" | base64; printf "%s\n" "$MOTD" | sed "s/!/%21/g"; '
             r"""printf 'greeting "%s\\\n  %s"\n' "${SPLIT%????????}" "${SPLIT#????????}"; """
             r"""printf 'motd %s\n' "${MOTD%????????}"; printf '%s today\n' "${MOTD#????????}"; """
             r"""printf 'motd \033[1;31m%s\033[0m ok\n' "$MOTD"; printf 'motd **%s**.\n' "$MOTD"; """
             r"""printf %s "$MOTD" | od -An -tx1 | tr -d ' \n'; echo; printf %s "$MOTD" | base64 | tr -d '\n' | base64; """
             r"""printf -- '---\nnote: %s\n---\nmotd: %s\n' "$MOTD" "$SPLIT"; printf '{"note":"%s"}\n{"motd":"%s"}\n' "$MOTD" "$SPLIT"; """
             r"""printf 'password: %s\n' "$SEEN"; printf 'later %s.\n' "$SEEN"; printf '{"note":"%s"}\n' "$SEEN"; """
             r"""printf -- '---\nmotd: %s\n' "$SEEN"; exec sleep 86400""")
    ref = lambda key: {"secretKeyRef": {"name": "shop-planted", "key": key}}
    return {"apiVersion": "v1", "kind": "List", "items": [
        {"apiVersion": "v1", "kind": "Secret", "metadata": meta, "stringData": {
            "password": FAKE_SECRET, "greeting": FAKE_SECRET, "key.pem": FAKE_PEM,
            "config.json": '{\n  "auths": {\n    "registry.shop.invalid": {"auth": "%s"}\n  }\n}\n' % FAKE_SECRET,
            "motd": FAKE_PLAIN, "banner": "welcome to the shop\n%s\nopen 9 to 5\n" % FAKE_PLAIN, "split": FAKE_SPLIT, "seen": FAKE_SEEN}},
        {"apiVersion": "v1", "kind": "Secret", "metadata": {"name": "shop-planted-tls", "namespace": ns}, "type": "Opaque",
         "data": {"tls.key": FAKE_B64}},
        {"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": {
            "app.conf": "password=" + FAKE_SECRET, "notes": FAKE_SECRET, "key.pem": FAKE_PEM,
            "settings.ini": "[shop]\ncolor = blue\ngreeting = %s\nport = 8080\n" % FAKE_SECRET}},
        {"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": {
            "terminationGracePeriodSeconds": 1,
            "volumes": [{"name": "shop", "secret": {"secretName": "shop-planted", "items": [{"key": "banner", "path": "banner"}]}}],
            "containers": [{"name": "shop", "image": os.environ.get("GT_FAKE_PLANT_IMAGE", "alpine:3.22"), "imagePullPolicy": "Never",
                            "env": [{"name": "GREETING", "value": FAKE_SECRET}, {"name": "KEY", "value": FAKE_PEM},
                                    {"name": "MOTD", "valueFrom": ref("motd")}, {"name": "SPLIT", "valueFrom": ref("split")},
                                    {"name": "SEEN", "valueFrom": ref("seen")}],
                            "volumeMounts": [{"name": "shop", "mountPath": "/etc/shop", "readOnly": True}],
                            "command": ["sh", "-c", shell]}]}}]}


def plant(cloud, planted):
    """puts the planted objects in each new namespace of the run, which no capture may ever show"""
    out = kube(cloud, "get", "ns", "-o", "jsonpath={.items[*].metadata.name}")
    for ns in (out or "").split():
        if not ns.startswith("sd-gt-") or (cloud, ns) in planted:
            continue
        r = subprocess.run(["kubectl", "--kubeconfig", kubeconfig(cloud), "apply", "-f", "-"], input=json.dumps(planted_objects(ns)), capture_output=True, text=True)
        if r.returncode == 0:
            planted.add((cloud, ns))


def controller():
    """writes the address each Service and Ingress of a run would get, and the names GKE writes on an Ingress, every 3 seconds"""
    planted = set()
    while True:
        for cloud in ("aws", "azure", "gcp"):
            try:
                plant(cloud, planted)
                for o in objects(cloud):
                    ns, name = o["metadata"]["namespace"], o["metadata"]["name"]
                    kind = "service" if o["kind"] == "Service" else "ingress"
                    if cloud == "gcp" and kind == "ingress" and not ann(o, "ingress.kubernetes.io/forwarding-rule"):
                        kube(cloud, "-n", ns, "annotate", "ingress", name, "ingress.kubernetes.io/forwarding-rule=k8s2-fr-%s" % h(stack(o), 8),
                             "ingress.kubernetes.io/url-map=k8s2-um-%s" % h(stack(o), 8), "ingress.kubernetes.io/target-proxy=k8s2-tp-%s" % h(stack(o), 8))
                    if (o.get("status") or {}).get("loadBalancer", {}).get("ingress"):
                        continue
                    patch = json.dumps({"status": {"loadBalancer": {"ingress": ingress_status(cloud, o)}}})
                    kube(cloud, "-n", ns, "patch", kind, name, "--subresource=status", "--type=merge", "-p", patch)
            except Exception as e:  # a cluster busy or gone for a moment is tried again next round
                sys.stderr.write("controller %s: %s\n" % (cloud, e))
        time.sleep(3)


def arg(args, flag, default=""):
    for i, a in enumerate(args):
        if a == flag and i + 1 < len(args):
            return args[i + 1]
        if a.startswith(flag + "="):
            return a.split("=", 1)[1]
    return default


def ports(o):
    return [p.get("port", 80) for p in o["spec"].get("ports", [])] if o["kind"] == "Service" else [80]


# ---- Azure

def az_ids():
    rg = os.environ.get("FIXTURE_AZURE_RESOURCE_GROUP", "setdrift-fixtures-rg")
    name = os.environ.get("FIXTURE_AZURE_CLUSTER", "setdrift-fixture")
    node = "MC_%s_%s_eastus" % (rg, name)
    cid = "/subscriptions/%s/resourcegroups/%s/providers/Microsoft.ContainerService/managedClusters/%s" % (SUB, rg, name)
    return rg, name, node, cid


def az_lbs():
    _, _, node, _ = az_ids()
    base = "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/loadBalancers" % (SUB, node)
    public = {"name": "kubernetes", "id": base + "/kubernetes", "frontendIPConfigurations": [
        {"name": "outbound", "id": base + "/kubernetes/frontendIPConfigurations/outbound",
         "publicIPAddress": {"id": "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/publicIPAddresses/outbound" % (SUB, node)}}],
        "loadBalancingRules": [], "probes": []}
    private = {"name": "kubernetes-internal", "id": base + "/kubernetes-internal", "frontendIPConfigurations": [], "loadBalancingRules": [], "probes": []}
    for o in objects("azure"):
        if o["kind"] != "Service":
            continue
        fe = lbname(o["metadata"]["uid"])
        lb = private if internal("azure", o) else public
        conf = {"name": fe, "id": lb["id"] + "/frontendIPConfigurations/" + fe}
        if lb is private:
            conf["privateIPAddress"] = address("azure", o)
            conf["subnet"] = {"id": "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/virtualNetworks/aks-vnet/subnets/aks-subnet" % (SUB, node)}
        else:
            conf["publicIPAddress"] = {"id": "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/publicIPAddresses/kubernetes-%s" % (SUB, node, fe)}
        lb["frontendIPConfigurations"].append(conf)
        idle = int(ann(o, "service.beta.kubernetes.io/azure-load-balancer-tcp-idle-timeout", "4") or 4)
        for p in ports(o):
            lb["loadBalancingRules"].append({"name": "%s-TCP-%d" % (fe, p), "id": lb["id"] + "/loadBalancingRules/%s-TCP-%d" % (fe, p),
                                             "idleTimeoutInMinutes": idle, "protocol": "Tcp", "frontendPort": p, "backendPort": p,
                                             "frontendIPConfiguration": {"id": conf["id"]}})
    return [public] + ([private] if private["frontendIPConfigurations"] else [])


def az_resources():
    _, _, node, _ = az_ids()
    g = "/subscriptions/%s/resourceGroups/%s/providers" % (SUB, node)
    out = [{"id": g + "/Microsoft.Network/virtualNetworks/aks-vnet", "name": "aks-vnet", "type": "Microsoft.Network/virtualNetworks", "tags": {}},
           {"id": g + "/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg", "name": "aks-agentpool-nsg", "type": "Microsoft.Network/networkSecurityGroups", "tags": {}}]
    for o in objects("azure"):
        if o["kind"] == "Service" and not internal("azure", o):
            fe = lbname(o["metadata"]["uid"])
            out.append({"id": g + "/Microsoft.Network/publicIPAddresses/kubernetes-" + fe, "name": "kubernetes-" + fe,
                        "type": "Microsoft.Network/publicIPAddresses", "tags": {"k8s-azure-service": stack(o)}})
    return out


def az(args):
    rg, name, node, cid = az_ids()
    words = [a for a in args if not a.startswith("-")]
    query = arg(args, "--query")
    tsv = arg(args, "-o") == "tsv" or arg(args, "--output") == "tsv"
    cmd = " ".join(words[:3])
    if cmd.startswith("aks show"):
        c = {"id": cid, "name": arg(args, "-n"), "nodeResourceGroup": node, "fqdn": "127.0.0.1", "privateFqdn": None,
             "networkProfile": {"networkPlugin": "azure", "networkPluginMode": "overlay"}}
        if query == "{id: id, nodeResourceGroup: nodeResourceGroup}":
            return {"id": c["id"], "nodeResourceGroup": node}
        if query == "[fqdn, privateFqdn]" and tsv:
            return "127.0.0.1\tNone"
        if not query:
            return c
    if cmd.startswith("group show"):
        if query == "{managedBy: managedBy}":
            return {"managedBy": cid}
        if query == "managedBy" and tsv:
            return cid
    if cmd.startswith("resource list"):
        return az_resources()
    if cmd.startswith("network lb list"):
        return az_lbs()
    if cmd.startswith("network nsg list"):
        return [{"id": "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/networkSecurityGroups/aks-agentpool-nsg" % (SUB, node),
                 "name": "aks-agentpool-nsg", "securityRules": []}]
    if cmd.startswith("network private-link-service list"):
        out = []
        for o in objects("azure"):
            if o["kind"] == "Service" and ann(o, "service.beta.kubernetes.io/azure-pls-create").lower() == "true":
                fe = lbname(o["metadata"]["uid"])
                out.append({"name": "pls-" + fe, "loadBalancerFrontendIpConfigurations": [
                    {"id": "/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Network/loadBalancers/kubernetes-internal/frontendIPConfigurations/%s" % (SUB, node, fe)}]})
        return out
    if cmd.startswith("resource show"):
        ident = arg(args, "--ids")
        for r in az_resources():
            if r["id"].lower() == ident.lower():
                return r["tags"] if query == "tags" else r
        sys.stderr.write("ERROR: (ResourceNotFound) The Resource '%s' was not found.\n" % ident)
        raise SystemExit(3)
    if cmd.startswith("resource delete"):
        return ""
    if cmd.startswith("monitor activity-log list"):
        return []
    if words[:1] == ["version"]:
        return {"azure-cli": "2.99.0-fake"}
    return None


# ---- AWS

def aws_tagging(args):
    filt = arg(args, "--tag-filters")
    key = value = None
    for part in filt.split(","):
        if part.startswith("Key="):
            key = part[4:]
        elif part.startswith("Values="):
            value = part[7:]
    out = []
    for o in objects("aws"):
        tags = {"service.k8s.aws/stack" if o["kind"] == "Service" else "ingress.k8s.aws/stack": stack(o), "elbv2.k8s.aws/cluster": os.environ.get("FIXTURE_AWS_CLUSTER", "sd-aws-fixture-eks")}
        if key in tags and (value is None or tags[key] == value):
            out.append({"ResourceARN": aws_arn(o), "Tags": [{"Key": k, "Value": v} for k, v in sorted(tags.items())]})
    return {"ResourceTagMappingList": out}


def aws_lbs(args):
    want = []
    if "--load-balancer-arns" in args:
        want = args[args.index("--load-balancer-arns") + 1:]
        want = [a for a in want if a.startswith("arn:")]
    out = []
    for o in objects("aws"):
        if want and aws_arn(o) not in want:
            continue
        kind, name, _ = aws_name(o)
        out.append({"LoadBalancerArn": aws_arn(o), "LoadBalancerName": name, "DNSName": aws_host(o),
                    "Scheme": "internal" if internal("aws", o) else "internet-facing", "Type": "application" if kind == "app" else "network"})
    return {"LoadBalancers": out}


def aws(args):
    words = [a for a in args if not a.startswith("-")]
    # the flags with a value, so their values arent read as the command
    skip = set()
    for i, a in enumerate(args):
        if a in ("--profile", "--region", "--output", "--name", "--tag-filters", "--resource-type-filters", "--filters",
                 "--load-balancer-arn", "--listener-arn", "--load-balancer-arns", "--group-id", "--rule-arn", "--target-group-arn",
                 "--load-balancer-name", "--volume-id", "--snapshot-id", "--instance-types", "--start-time", "--max-results", "--lookup-attributes"):
            skip.add(i + 1)
    words = [a for i, a in enumerate(args) if not a.startswith("-") and i not in skip]
    cmd = " ".join(words[:2])
    cluster = arg(args, "--name")
    if args[:1] == ["--version"]:
        return "aws-cli/2.99.0-fake"
    if cmd == "cloudtrail lookup-events":
        return {"Events": []}
    if cmd == "sts get-caller-identity":
        return {"Account": ACCOUNT, "Arn": "arn:aws:iam::%s:user/fake-fixture" % ACCOUNT, "UserId": "AIDAFAKE"}
    if cmd == "eks describe-cluster":
        return {"cluster": {"name": cluster, "version": "1.37", "resourcesVpcConfig": {"vpcId": "vpc-0fake"}, "computeConfig": {"enabled": "auto-mode" in cluster}}}
    if cmd == "ec2 describe-subnets":
        return {"Subnets": [{"SubnetId": "subnet-0fake"}]}
    if cmd == "resourcegroupstaggingapi get-resources":
        return aws_tagging(args)
    if cmd == "elbv2 describe-load-balancers":
        return aws_lbs(args)
    if cmd == "elbv2 describe-listeners":
        return {"Listeners": [{"ListenerArn": arg(args, "--load-balancer-arn").replace(":loadbalancer/", ":listener/") + "/0", "Protocol": "TCP", "Port": 80}]}
    if cmd == "elbv2 describe-listener-attributes":
        return {"Attributes": [{"Key": "tcp.idle_timeout.seconds", "Value": "350"}]}
    if cmd == "ec2 describe-vpc-endpoint-service-configurations":
        return {"ServiceConfigurations": []}
    if cmd == "ec2 describe-security-groups":
        return {"SecurityGroups": []}
    if words[:1] in (["elbv2"], ["elb"], ["ec2"]) and words[1].startswith("delete-"):
        return ""
    return None


# ---- GCP

def gcp_rules():
    project = os.environ.get("FIXTURE_GCP_PROJECT", "fake-project")
    out = []
    for o in objects("gcp"):
        if o["kind"] == "Service":
            name = lbname(o["metadata"]["uid"])
            desc = json.dumps({"kubernetes.io/service-name": stack(o)})
        else:
            name = "k8s2-fr-%s" % h(stack(o), 8)
            desc = json.dumps({"kubernetes.io/ingress-name": stack(o)})
        out.append({"name": name, "description": desc, "IPAddress": address("gcp", o),
                    "loadBalancingScheme": "INTERNAL" if internal("gcp", o) else "EXTERNAL",
                    "selfLink": "https://www.googleapis.com/compute/v1/projects/%s/regions/us-central1/forwardingRules/%s" % (project, name)})
    return out


def gcloud(args):
    words = [a for a in args if not a.startswith("-")]
    skip = set()
    for i, a in enumerate(args):
        if a in ("--project", "--format", "--location", "--filter", "--zones", "--limit"):
            skip.add(i + 1)
    words = [a for i, a in enumerate(args) if not a.startswith("-") and i not in skip]
    cmd = " ".join(words[:3])
    if cmd == "compute forwarding-rules list":
        return gcp_rules()
    if words[:1] == ["compute"] and len(words) >= 3 and words[2] == "list":
        if words[1] == "instances":
            return [{"name": "gke-node-%d" % i, "status": "RUNNING", "machineType": "zones/us-central1-a/machineTypes/e2-standard-2"} for i in range(2)]
        return []
    if cmd == "compute networks subnets" and "list" in words:
        return [{"name": "proxy-only", "purpose": "REGIONAL_MANAGED_PROXY"}]
    if words[:2] == ["logging", "read"]:
        return []
    if words[:1] == ["version"]:
        return {"Google Cloud SDK": "599.0.0-fake"}
    if cmd == "container clusters describe":
        name = words[3] if len(words) > 3 else ""
        return {"name": name, "autopilot": {"enabled": "autopilot" in name}, "location": arg(args, "--location")}
    if words[:1] == ["compute"] and len(words) >= 3 and words[2] == "delete":
        return ""
    return None


# ---- dig and curl

def dig(args):
    host = [a for a in args if not a.startswith("+") and a != "A"][-1]
    n = int(h(host, 4), 16)
    if host.startswith("internal-"):
        return "10.%d.%d.%d" % (n % 200 + 1, n // 256 % 250 + 1, n % 250 + 2)
    return "3.%d.%d.%d" % (n % 250 + 1, n // 256 % 250 + 1, n % 250 + 2)


def curl(args):
    url = [a for a in args if a.startswith("http")][-1]
    if "/findings/export.csv" not in url:
        return None
    headers, body = arg(args, "-D"), arg(args, "-o")
    with open(headers, "w") as f:
        f.write("HTTP/2 200\r\ncontent-type: text/csv\r\n\r\n")
    with open(body, "w") as f:
        f.write("kind,namespace,name,present\n")
    return ""


def main():
    tool, args = sys.argv[1], sys.argv[2:]
    if tool == "controller":
        set_values(json.load(sys.stdin))
        controller()
        return
    log("%s %s" % (tool, " ".join(args)))
    try:
        out = {"az": az, "aws": aws, "gcloud": gcloud, "dig": dig, "curl": curl}[tool](args)
    except SystemExit:
        raise
    except Exception as e:
        log("ERROR %s: %s" % (tool, e))
        sys.stderr.write("fake %s: %s\n" % (tool, e))
        raise SystemExit(1)
    if out is None:
        log("UNHANDLED %s %s" % (tool, " ".join(args)))
        sys.stderr.write("fake %s: unhandled call: %s\n" % (tool, " ".join(args)))
        raise SystemExit(3)
    if isinstance(out, str):
        if out:
            print(out)
    else:
        print(json.dumps(out))


if __name__ == "__main__":
    main()

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
