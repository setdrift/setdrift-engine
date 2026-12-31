// turns what a cloud's API answered into plain words, internal or external, with the evidence for every mapping
// it holds no rule of setdrift's, each row is the cloud's own meaning of its own value

package compare

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Fact is what one probe printed, the cloud's API answers as they came, normalized later by Normalize
type Fact struct {
	// Case is the case's id
	Case string `json:"case"`
	// Side is source or target
	Side string `json:"side"`
	// Run is the run's key for a target fact, empty for the source
	Run string `json:"run,omitempty"`
	// Cloud is aws, azure or gcp
	Cloud string `json:"cloud"`
	// Probe is the probe that read it
	Probe string `json:"probe"`
	// Raw are the API answers by name, as the cloud's CLI printed them
	Raw map[string]json.RawMessage `json:"raw"`
	// Versions are the cluster's and controllers' versions when it was read, recorded with every result
	Versions map[string]string `json:"versions,omitempty"`
	// Error is why the probe couldnt read a fact, like a deadline that passed, empty when it read one
	Error string `json:"error,omitempty"`
}

// Row is one mapping of a cloud's API value to its plain meaning, each with its evidence, a unit test on a recorded response, and a source probe that checks it
type Row struct {
	// Probe and Cloud are where the value is read
	Probe string
	Cloud string
	// Field is the normalized field the row gives
	Field string
	// Raw is the API's value, like internet-facing
	Raw string
	// Meaning is the plain word, like external
	Meaning string
	// Evidence is where the cloud says so
	Evidence []string
	// Any says the row converts every value, like minutes to seconds, so any expected value of the field checks it
	Any bool
	// Generic says the row is Kubernetes' own behavior on every cloud, so an expected target fact checks it too
	Generic bool
}

// the evidence the rows share, each read on the day it says
const (
	evLBCServiceDocs = "https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/service/annotations/ read 2026-12-29"
	evLBCIngressDocs = "https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/ read 2026-12-29"
	evAKSInternal    = "https://learn.microsoft.com/en-us/azure/aks/internal-lb read 2026-12-29"
	evAzureInternal  = "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:4326-4332"
	evAzureSuffix    = "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/consts/consts.go:404"
	evAzureIdle      = "kubernetes-sigs/cloud-provider-azure@v1.37.7 pkg/provider/azure_loadbalancer.go:3548-3561"
	evGKEService     = "https://docs.cloud.google.com/kubernetes-engine/docs/concepts/service-load-balancer read 2026-12-29"
	evGCPInternal    = "kubernetes/cloud-provider-gcp@v37.3.18 providers/gce/gce_loadbalancer_internal.go:110,197"
	evGCPAnnotations = "kubernetes/cloud-provider-gcp@v37.3.18 providers/gce/gce_annotations.go:115-139"
	evIngressScheme  = "kubernetes/ingress-gce@v1.44.3 pkg/loadbalancers/l7s.go:205-213"
	evGKEIngress     = "https://docs.cloud.google.com/kubernetes-engine/docs/concepts/ingress read 2026-12-29"
	evNLBIdle        = "https://docs.aws.amazon.com/elasticloadbalancing/latest/network/update-idle-timeout.html read 2026-12-29"
	evRFC1918        = "https://www.rfc-editor.org/rfc/rfc1918.txt read 2026-12-29"
	evNoKindMatch    = "kubernetes/apimachinery@v0.38.0 pkg/api/meta/errors.go:114-118"
	evFinalizers     = "https://kubernetes.io/docs/concepts/overview/working-with-objects/finalizers/ read 2026-12-29"
	evEKSCompute     = "https://docs.aws.amazon.com/eks/latest/APIReference/API_ComputeConfigResponse.html read 2026-12-29"
	evGKEAutopilot   = "https://docs.cloud.google.com/kubernetes-engine/docs/reference/rest/v1/projects.locations.clusters read 2026-12-29"
	evLBCImage       = "kubernetes-sigs/aws-load-balancer-controller@v3.8.0 helm/aws-load-balancer-controller/values.yaml:10-11"
	evLBCTagging     = "https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/service/nlb/ read 2026-12-29"
)

// Rows are every mapping Normalize uses, the completeness gate fails when one is never checked by a source probe
var Rows = []Row{
	{Probe: "lb-exposure", Cloud: "aws", Field: "exposure", Raw: "internet-facing", Meaning: "external", Evidence: []string{evLBCServiceDocs}},
	{Probe: "lb-exposure", Cloud: "aws", Field: "exposure", Raw: "internal", Meaning: "internal", Evidence: []string{evLBCServiceDocs}},
	{Probe: "lb-exposure", Cloud: "aws", Field: "controller", Raw: "elbv2.k8s.aws/cluster", Meaning: "aws-load-balancer-controller", Evidence: []string{evLBCTagging}},
	{Probe: "lb-exposure", Cloud: "azure", Field: "exposure", Raw: "publicIPAddress", Meaning: "external", Evidence: []string{evAKSInternal, evAzureInternal}},
	{Probe: "lb-exposure", Cloud: "azure", Field: "exposure", Raw: "privateIPAddress", Meaning: "internal", Evidence: []string{evAKSInternal, evAzureSuffix}},
	{Probe: "lb-exposure", Cloud: "gcp", Field: "exposure", Raw: "EXTERNAL", Meaning: "external", Evidence: []string{evGKEService, evGCPAnnotations}},
	{Probe: "lb-exposure", Cloud: "gcp", Field: "exposure", Raw: "INTERNAL", Meaning: "internal", Evidence: []string{evGCPInternal, evGCPAnnotations}},
	{Probe: "lb-exposure", Cloud: "*", Field: "address", Raw: "RFC 1918", Meaning: "private", Evidence: []string{evRFC1918}},
	{Probe: "idle-timeout", Cloud: "aws", Field: "idle_timeout_seconds", Raw: "tcp.idle_timeout.seconds", Meaning: "seconds", Evidence: []string{evNLBIdle}, Any: true},
	{Probe: "idle-timeout", Cloud: "azure", Field: "idle_timeout_seconds", Raw: "idleTimeoutInMinutes", Meaning: "minutes times 60", Evidence: []string{evAzureIdle}, Any: true},
	{Probe: "ingress-exposure", Cloud: "aws", Field: "exposure", Raw: "internet-facing", Meaning: "external", Evidence: []string{evLBCIngressDocs}},
	{Probe: "ingress-exposure", Cloud: "aws", Field: "exposure", Raw: "internal", Meaning: "internal", Evidence: []string{evLBCIngressDocs}},
	{Probe: "ingress-exposure", Cloud: "gcp", Field: "exposure", Raw: "EXTERNAL", Meaning: "external", Evidence: []string{evIngressScheme, evGKEIngress}},
	{Probe: "ingress-exposure", Cloud: "gcp", Field: "exposure", Raw: "INTERNAL_MANAGED", Meaning: "internal", Evidence: []string{evIngressScheme, evGKEIngress}},
	{Probe: "kind-served", Cloud: "*", Field: "served", Raw: "kind not in discovery", Meaning: "false", Evidence: []string{evNoKindMatch}, Generic: true},
	{Probe: "finalizer", Cloud: "*", Field: "stuck", Raw: "present after delete", Meaning: "true", Evidence: []string{evFinalizers}, Generic: true},
	{Probe: "cluster-platform", Cloud: "aws", Field: "variant", Raw: "computeConfig.enabled", Meaning: "auto-mode", Evidence: []string{evEKSCompute}},
	{Probe: "cluster-platform", Cloud: "gcp", Field: "variant", Raw: "autopilot.enabled", Meaning: "autopilot", Evidence: []string{evGKEAutopilot}},
	{Probe: "components", Cloud: "*", Field: "lbc", Raw: "aws-load-balancer-controller", Meaning: "present", Evidence: []string{evLBCImage}},
}

// mean takes the table a value is read under, the cloud, the field and the API's value, and gives back the value's meaning from Rows
// every mapping a normalizer makes goes through it, so the gate's check that each row is proved is a check of the mappings in use
func mean(table, cloud, field, raw string) (string, error) {
	for _, r := range Rows {
		if r.Probe == table && (r.Cloud == cloud || r.Cloud == "*") && r.Field == field && r.Raw == raw {
			return r.Meaning, nil
		}
	}
	return "", Faultf("%s %s %s has a value no row maps, the fact file holds it", table, cloud, field)
}

// must takes the table, cloud, field and value of a mapping the code itself names and gives back its meaning, a missing row is a bug of this file
func must(table, cloud, field, raw string) string {
	m, err := mean(table, cloud, field, raw)
	if err != nil {
		panic(fmt.Sprintf("no row maps %s %s %s %q", table, cloud, field, raw))
	}
	return m
}

// Normalize takes a fact and gives back its plain fields, failing when the API answers dont hold what the probe needs
func Normalize(f Fact) (map[string]string, error) {
	if f.Error != "" {
		return nil, Faultf("the %s probe read no fact, the fact file says why", NameOf(f.Probe))
	}
	switch f.Probe {
	case "lb-exposure", "idle-timeout", "private-link":
		return normalizeService(f)
	case "ingress-exposure":
		return normalizeIngress(f)
	case "ingress-class":
		return normalizeIngressClass(f)
	case "kind-served":
		return normalizeKindServed(f)
	case "finalizer":
		return normalizeFinalizer(f)
	case "cluster-platform":
		return normalizePlatform(f)
	case "components":
		return normalizeComponents(f)
	case "storage-class":
		return normalizeStorageClass(f)
	case "storage-provision":
		return normalizeStorageProvision(f)
	}
	return nil, Faultf("probe %s has no normalizer", NameOf(f.Probe))
}

// kubeObject is the part of a Kubernetes object the normalizers read
type kubeObject struct {
	Metadata struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		UID         string            `json:"uid"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		LoadBalancerClass *string `json:"loadBalancerClass"`
		IngressClassName  *string `json:"ingressClassName"`
		Controller        string  `json:"controller"`
	} `json:"spec"`
	Status struct {
		LoadBalancer struct {
			Ingress []struct {
				IP       string `json:"ip"`
				Hostname string `json:"hostname"`
			} `json:"ingress"`
		} `json:"loadBalancer"`
	} `json:"status"`
}

// decode takes a fact and the name of one of its answers and decodes it into v, failing when its missing
func decode(f Fact, name string, v any) error {
	b, ok := f.Raw[name]
	if !ok || len(b) == 0 || string(b) == "null" {
		return Faultf("the %s probe on %s gave no %s", NameOf(f.Probe), NameOf(f.Cloud), name)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return Within(err, "decoding %s", name)
	}
	return nil
}

// normalizeService takes a fact about a Service of type LoadBalancer and gives back its exposure, controller, address and class
func normalizeService(f Fact) (map[string]string, error) {
	var svc kubeObject
	if err := decode(f, "service", &svc); err != nil {
		return nil, err
	}
	out := map[string]string{"class": "none"}
	if svc.Spec.LoadBalancerClass != nil && *svc.Spec.LoadBalancerClass != "" {
		out["class"] = *svc.Spec.LoadBalancerClass
	}
	var err error
	switch f.Cloud {
	case "aws":
		err = awsService(f, svc, out)
	case "azure":
		err = azureService(f, svc, out)
	case "gcp":
		err = gcpService(f, svc, out)
	default:
		err = Faultf("cloud %s isnt aws, azure or gcp", NameOf(f.Cloud))
	}
	if err != nil {
		return nil, err
	}
	addr, err := addressOf(f, svc)
	if err != nil {
		return nil, err
	}
	out["address"] = addr
	// checking that the address agrees with the exposure, an internal load balancer with a public address is a fact that cant be trusted
	if out["exposure"] == "internal" && addr == "public" {
		return nil, Faultf("the load balancer reads internal but its address is public")
	}
	if out["exposure"] == "external" && addr == "private" {
		return nil, Faultf("the load balancer reads external but its address is private")
	}
	return out, nil
}

// addressOf takes a Service fact and says whether its status address is private or public, none when it has none
// a hostname, as on AWS, is read through the addresses the probe resolved it to, in raw address_ips
func addressOf(f Fact, svc kubeObject) (string, error) {
	var ips []string
	for _, in := range svc.Status.LoadBalancer.Ingress {
		if in.IP != "" {
			ips = append(ips, in.IP)
		}
	}
	if len(ips) == 0 {
		if _, ok := f.Raw["address_ips"]; ok {
			if err := decode(f, "address_ips", &ips); err != nil {
				return "", err
			}
		}
	}
	return classifyAddresses(ips)
}

// classifyAddresses takes addresses and says whether all are private, all public, or none, a mix is an error
func classifyAddresses(ips []string) (string, error) {
	if len(ips) == 0 {
		return "none", nil
	}
	seen := map[string]bool{}
	for _, s := range ips {
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil {
			return "", Faultf("an address the Service reads isnt an IP")
		}
		if a.IsPrivate() {
			seen[must("lb-exposure", "*", "address", "RFC 1918")] = true
		} else {
			seen["public"] = true
		}
	}
	if len(seen) > 1 {
		return "", Faultf("the addresses are both private and public")
	}
	for k := range seen {
		return k, nil
	}
	return "none", nil
}

// awsTagging is the answer of aws resourcegroupstaggingapi get-resources
type awsTagging struct {
	ResourceTagMappingList []struct {
		ResourceARN string `json:"ResourceARN"`
		Tags        []struct {
			Key   string `json:"Key"`
			Value string `json:"Value"`
		} `json:"Tags"`
	} `json:"ResourceTagMappingList"`
	// SecurityGroupRefs are the sweep's, a security group and the group of the run one of its rules lets in
	SecurityGroupRefs []struct {
		GroupID           string `json:"GroupId"`
		ReferencedGroupID string `json:"ReferencedGroupId"`
	} `json:"SecurityGroupRefs"`
}

// awsLoadBalancer is one load balancer of aws elbv2 or elb describe-load-balancers
type awsLoadBalancer struct {
	LoadBalancerArn  string `json:"LoadBalancerArn"`
	LoadBalancerName string `json:"LoadBalancerName"`
	Scheme           string `json:"Scheme"`
	Type             string `json:"Type"`
	DNSName          string `json:"DNSName"`
}

// awsService takes a Service fact on AWS and fills out with its exposure, controller and idle timeout
// it finds the load balancer by the tags the LBC wrote, service.k8s.aws/stack and elbv2.k8s.aws/cluster, or by its DNS name
func awsService(f Fact, svc kubeObject, out map[string]string) error {
	var tags awsTagging
	if err := decode(f, "tagging", &tags); err != nil {
		return err
	}
	stack := svc.Metadata.Namespace + "/" + svc.Metadata.Name
	var arn, controller string
	for _, m := range tags.ResourceTagMappingList {
		if !strings.Contains(m.ResourceARN, ":loadbalancer/") {
			continue
		}
		keys := map[string]string{}
		for _, t := range m.Tags {
			keys[t.Key] = t.Value
		}
		switch {
		case keys["service.k8s.aws/stack"] == stack && keys["elbv2.k8s.aws/cluster"] != "":
			arn, controller = m.ResourceARN, must("lb-exposure", "aws", "controller", "elbv2.k8s.aws/cluster")
		case keys["kubernetes.io/service-name"] == stack:
			// the legacy cloud provider's tag, the fixture's LBC webhook leaves it nothing to build, so no row maps it yet
			return Faultf("load balancer %s was built by the legacy cloud provider, which no row maps yet", NameOf(m.ResourceARN))
		}
	}
	var lb awsLoadBalancer
	var err error
	if arn == "" {
		// a load balancer tagged another way, like EKS Auto Mode's, is found by the DNS name in the Service's status
		lb, err = awsByHostname(f, svc)
		if err != nil {
			return Within(err, "no load balancer is tagged for Service %s", NameOf(stack))
		}
		controller = "untagged"
	} else if lb, err = awsFind(f, arn); err != nil {
		return err
	}
	out["controller"] = controller
	if out["exposure"], err = mean("lb-exposure", "aws", "exposure", lb.Scheme); err != nil {
		return Within(err, "load balancer %s", NameOf(lb.LoadBalancerName))
	}
	if f.Probe == "idle-timeout" {
		s, err := awsIdle(f, lb)
		if err != nil {
			return err
		}
		out["idle_timeout_seconds"] = s
	}
	if f.Probe == "private-link" {
		pl, err := awsEndpointService(f, lb)
		if err != nil {
			return err
		}
		out["private_link"] = pl
	}
	return nil
}

// awsByHostname takes a Service fact and finds its load balancer by the DNS name in its status
func awsByHostname(f Fact, svc kubeObject) (awsLoadBalancer, error) {
	host := ""
	for _, in := range svc.Status.LoadBalancer.Ingress {
		if in.Hostname != "" {
			host = in.Hostname
		}
	}
	if host == "" {
		return awsLoadBalancer{}, Faultf("the Service has no hostname yet")
	}
	var v2 struct {
		LoadBalancers []awsLoadBalancer `json:"LoadBalancers"`
	}
	if _, ok := f.Raw["elbv2"]; ok {
		if err := decode(f, "elbv2", &v2); err != nil {
			return awsLoadBalancer{}, err
		}
	}
	for _, lb := range v2.LoadBalancers {
		if strings.EqualFold(lb.DNSName, host) {
			return lb, nil
		}
	}
	return awsLoadBalancer{}, Faultf("no load balancer has the DNS name %s", NameOf(host))
}

// awsEndpointService takes a fact and a load balancer and says whether a VPC endpoint service fronts it
func awsEndpointService(f Fact, lb awsLoadBalancer) (string, error) {
	var v struct {
		ServiceConfigurations []struct {
			NetworkLoadBalancerArns []string `json:"NetworkLoadBalancerArns"`
		} `json:"ServiceConfigurations"`
	}
	if err := decode(f, "endpoint_services", &v); err != nil {
		return "", err
	}
	// an answer with no list at all isnt an empty one
	if v.ServiceConfigurations == nil {
		return "", Faultf("the endpoint_services answer has no ServiceConfigurations")
	}
	for _, c := range v.ServiceConfigurations {
		if slices.Contains(c.NetworkLoadBalancerArns, lb.LoadBalancerArn) {
			return "true", nil
		}
	}
	return "false", nil
}

// awsFind takes a fact and an ARN and gives back the load balancer of that ARN from the describe answers, NLB and ALB in elbv2, Classic in elb
func awsFind(f Fact, arn string) (awsLoadBalancer, error) {
	var v2 struct {
		LoadBalancers []awsLoadBalancer `json:"LoadBalancers"`
	}
	if _, ok := f.Raw["elbv2"]; ok {
		if err := decode(f, "elbv2", &v2); err != nil {
			return awsLoadBalancer{}, err
		}
		for _, lb := range v2.LoadBalancers {
			if lb.LoadBalancerArn == arn {
				return lb, nil
			}
		}
	}
	var v1 struct {
		LoadBalancerDescriptions []awsLoadBalancer `json:"LoadBalancerDescriptions"`
	}
	if _, ok := f.Raw["elb"]; ok {
		if err := decode(f, "elb", &v1); err != nil {
			return awsLoadBalancer{}, err
		}
		for _, lb := range v1.LoadBalancerDescriptions {
			if strings.HasSuffix(arn, "/"+lb.LoadBalancerName) {
				lb.Type = "classic"
				return lb, nil
			}
		}
	}
	return awsLoadBalancer{}, Faultf("load balancer %s isnt in the describe answers", NameOf(arn))
}

// awsIdle takes a fact and its load balancer and gives back the idle timeout in seconds
// an NLB holds it on its TCP listener's attributes, a Classic load balancer in its connection settings
func awsIdle(f Fact, lb awsLoadBalancer) (string, error) {
	if lb.Type == "classic" {
		var a struct {
			LoadBalancerAttributes struct {
				ConnectionSettings struct {
					IdleTimeout int `json:"IdleTimeout"`
				} `json:"ConnectionSettings"`
			} `json:"LoadBalancerAttributes"`
		}
		if err := decode(f, "elb_attributes", &a); err != nil {
			return "", err
		}
		return strconv.Itoa(a.LoadBalancerAttributes.ConnectionSettings.IdleTimeout), nil
	}
	var a struct {
		Attributes []struct {
			Key   string `json:"Key"`
			Value string `json:"Value"`
		} `json:"Attributes"`
	}
	if err := decode(f, "listener_attributes", &a); err != nil {
		return "", err
	}
	for _, kv := range a.Attributes {
		if kv.Key == "tcp.idle_timeout.seconds" {
			return kv.Value, nil
		}
	}
	return "", Faultf("the listener has no tcp.idle_timeout.seconds")
}

// azureLB is one load balancer of az network lb list, the parts the normalizer reads
type azureLB struct {
	Name     string `json:"name"`
	Frontend []struct {
		Name             string          `json:"name"`
		PrivateIPAddress string          `json:"privateIPAddress"`
		PublicIPAddress  json.RawMessage `json:"publicIPAddress"`
	} `json:"frontendIPConfigurations"`
	Rules []struct {
		Name                 string `json:"name"`
		IdleTimeoutInMinutes *int   `json:"idleTimeoutInMinutes"`
		Frontend             struct {
			ID string `json:"id"`
		} `json:"frontendIPConfiguration"`
	} `json:"loadBalancingRules"`
}

// LBName takes a Service's uid and gives back the name the cloud providers give its load balancer, a and the uid without dashes, cut to 32 characters
// k8s.io/cloud-provider@v0.37.4 cloud.go:89-98, DefaultLoadBalancerName, which cloud-provider-azure@v1.37.7 azure_loadbalancer.go:534-535 and GKE use
func LBName(uid string) string {
	n := "a" + strings.ReplaceAll(uid, "-", "")
	if len(n) > 32 {
		n = n[:32]
	}
	return n
}

// OwnsPart takes a part's name and a Service's LBName and says whether the part is the Service's
// AKS names a Service's frontend the LBName, or the LBName, - and the subnet, and its rules and probes the LBName, - and protocol and port,
// cloud-provider-azure@v1.37.7 azure_loadbalancer.go:5210-5230 and azure_standard.go:286-303,315-318, so a longer uid sharing the start never matches
func OwnsPart(name, lbName string) bool { return name == lbName || strings.HasPrefix(name, lbName+"-") }

// azureFrontend gives back the name AKS gives a Service's frontend, and the start of its rules' and probes' names
func azureFrontend(svc kubeObject) string { return LBName(svc.Metadata.UID) }

// azureService takes a Service fact on AKS and fills out with its exposure and idle timeout and Private Link service
// a frontend with a public IP address is external, one with only a private address in a subnet is internal
func azureService(f Fact, svc kubeObject, out map[string]string) error {
	var lbs []azureLB
	if err := decode(f, "lbs", &lbs); err != nil {
		return err
	}
	fe := azureFrontend(svc)
	out["controller"] = "cloud-provider-azure"
	for _, lb := range lbs {
		for _, c := range lb.Frontend {
			if !OwnsPart(c.Name, fe) {
				continue
			}
			switch {
			case len(c.PublicIPAddress) > 0 && string(c.PublicIPAddress) != "null":
				out["exposure"] = must("lb-exposure", "azure", "exposure", "publicIPAddress")
			case c.PrivateIPAddress != "":
				out["exposure"] = must("lb-exposure", "azure", "exposure", "privateIPAddress")
			default:
				return Faultf("frontend %s has neither a public nor a private address", NameOf(c.Name))
			}
			if f.Probe == "idle-timeout" {
				s, err := azureIdle(lb, fe)
				if err != nil {
					return err
				}
				out["idle_timeout_seconds"] = s
			}
			if f.Probe == "private-link" {
				pl, err := azurePrivateLink(f, c.Name)
				if err != nil {
					return err
				}
				out["private_link"] = pl
			}
			return nil
		}
	}
	return Faultf("no frontend %s for Service %s/%s in the node resource group", NameOf(fe), NameOf(svc.Metadata.Namespace), NameOf(svc.Metadata.Name))
}

// azureIdle takes a load balancer and a frontend name and gives back its rules' idle timeout in seconds, all rules of a Service must agree
func azureIdle(lb azureLB, fe string) (string, error) {
	var got []int
	for _, r := range lb.Rules {
		if OwnsPart(r.Name, fe) && r.IdleTimeoutInMinutes != nil {
			got = append(got, *r.IdleTimeoutInMinutes)
		}
	}
	if len(got) == 0 {
		return "", Faultf("no load balancing rule %s* has an idle timeout", NameOf(fe))
	}
	slices.Sort(got)
	if got[0] != got[len(got)-1] {
		return "", Faultf("the rules of %s disagree on the idle timeout, %v", NameOf(fe), got)
	}
	return strconv.Itoa(got[0] * 60), nil
}

// azurePrivateLink takes a fact and a frontend name and says whether a Private Link service uses that frontend
func azurePrivateLink(f Fact, frontend string) (string, error) {
	var pls []struct {
		Frontends []struct {
			ID string `json:"id"`
		} `json:"loadBalancerFrontendIpConfigurations"`
	}
	if err := decode(f, "pls", &pls); err != nil {
		return "", err
	}
	for _, p := range pls {
		for _, fe := range p.Frontends {
			if strings.HasSuffix(fe.ID, "/frontendIPConfigurations/"+frontend) {
				return "true", nil
			}
		}
	}
	return "false", nil
}

// gcpForwardingRule is one forwarding rule of gcloud compute forwarding-rules list
type gcpForwardingRule struct {
	Name                string `json:"name"`
	Description         string `json:"description"`
	LoadBalancingScheme string `json:"loadBalancingScheme"`
	IPAddress           string `json:"IPAddress"`
	SelfLink            string `json:"selfLink"`
}

// gcpService takes a Service fact on GKE and fills out with its exposure, GKE has no L4 idle timeout setting so that reads none
// it finds the forwarding rule by the Service named in its description, or by the a<uid> name GKE gives it
func gcpService(f Fact, svc kubeObject, out map[string]string) error {
	var rules []gcpForwardingRule
	if err := decode(f, "forwarding_rules", &rules); err != nil {
		return err
	}
	stack := svc.Metadata.Namespace + "/" + svc.Metadata.Name
	lbName := ""
	if svc.Metadata.UID != "" {
		lbName = LBName(svc.Metadata.UID)
	}
	out["controller"] = "gke"
	mine := func(r gcpForwardingRule) bool {
		var desc map[string]any
		_ = json.Unmarshal([]byte(r.Description), &desc)
		named := str(desc["kubernetes.io/service-name"]) == stack || str(desc["networking.gke.io/service-name"]) == stack
		return named || (lbName != "" && strings.Contains(r.Name, lbName))
	}
	for _, r := range rules {
		if !mine(r) {
			continue
		}
		var err error
		if out["exposure"], err = mean("lb-exposure", "gcp", "exposure", r.LoadBalancingScheme); err != nil {
			return Within(err, "forwarding rule %s", NameOf(r.Name))
		}
		if f.Probe == "idle-timeout" {
			out["idle_timeout_seconds"] = "none"
		}
		if f.Probe == "private-link" {
			// a Service of two protocols has two rules, an attachment may front either
			pl, err := gcpServiceAttachment(f, slices.DeleteFunc(slices.Clone(rules), func(r gcpForwardingRule) bool { return !mine(r) }))
			if err != nil {
				return err
			}
			out["private_link"] = pl
		}
		return nil
	}
	return Faultf("no forwarding rule is for Service %s", NameOf(stack))
}

// gcpServiceAttachment takes a fact and a Service's forwarding rules and says whether one of GCP's service attachments targets one of them
// it reads gcloud compute service-attachments describe's targetService, never the cluster's ServiceAttachment object, which the translation writes
func gcpServiceAttachment(f Fact, rules []gcpForwardingRule) (string, error) {
	var list []struct {
		SelfLink      string `json:"selfLink"`
		TargetService string `json:"targetService"`
	}
	if err := decode(f, "service_attachments", &list); err != nil {
		return "", err
	}
	// path is a resource's URL from its project on, so one written with another API version or host still matches
	path := func(u string) string {
		if i := strings.Index(u, "projects/"); i >= 0 {
			return u[i:]
		}
		return ""
	}
	found := "false"
	for _, a := range list {
		if path(a.TargetService) == "" {
			return "", Faultf("couldnt tell what the service attachment %s targets, its targetService is %s", NameOf(a.SelfLink), NameOf(a.TargetService))
		}
		for _, r := range rules {
			if path(r.SelfLink) == "" {
				return "", Faultf("couldnt tell whether an attachment targets forwarding rule %s, it has no selfLink", NameOf(r.Name))
			}
			if path(r.SelfLink) == path(a.TargetService) {
				found = "true"
			}
		}
	}
	return found, nil
}

// normalizeIngress takes a fact about an Ingress and gives back the exposure of the L7 load balancer it built
func normalizeIngress(f Fact) (map[string]string, error) {
	var ing kubeObject
	if err := decode(f, "ingress", &ing); err != nil {
		return nil, err
	}
	out := map[string]string{}
	switch f.Cloud {
	case "aws":
		var tags awsTagging
		if err := decode(f, "tagging", &tags); err != nil {
			return nil, err
		}
		stack := ing.Metadata.Namespace + "/" + ing.Metadata.Name
		arn := ""
		for _, m := range tags.ResourceTagMappingList {
			for _, t := range m.Tags {
				if t.Key == "ingress.k8s.aws/stack" && t.Value == stack && strings.Contains(m.ResourceARN, ":loadbalancer/app/") {
					arn = m.ResourceARN
				}
			}
		}
		if arn == "" {
			return nil, Faultf("no ALB is tagged for Ingress %s", NameOf(stack))
		}
		lb, err := awsFind(f, arn)
		if err != nil {
			return nil, err
		}
		out["controller"] = "aws-load-balancer-controller"
		if out["exposure"], err = mean("ingress-exposure", "aws", "exposure", lb.Scheme); err != nil {
			return nil, Within(err, "ALB %s", NameOf(lb.LoadBalancerName))
		}
	case "gcp":
		var rules []gcpForwardingRule
		if err := decode(f, "forwarding_rules", &rules); err != nil {
			return nil, err
		}
		// GKE writes the forwarding rule's name on the Ingress, ingress.kubernetes.io/forwarding-rule, ingress-gce pkg/annotations/ingress.go:96
		name := ing.Metadata.Annotations["ingress.kubernetes.io/forwarding-rule"]
		if name == "" {
			name = ing.Metadata.Annotations["ingress.kubernetes.io/https-forwarding-rule"]
		}
		if name == "" {
			return nil, Faultf("the Ingress names no forwarding rule yet")
		}
		out["controller"] = "ingress-gce"
		for _, r := range rules {
			if r.Name != name {
				continue
			}
			m, err := mean("ingress-exposure", "gcp", "exposure", r.LoadBalancingScheme)
			if err != nil {
				return nil, Within(err, "forwarding rule %s", NameOf(r.Name))
			}
			out["exposure"] = m
		}
		if out["exposure"] == "" {
			return nil, Faultf("forwarding rule %s isnt in the list", NameOf(name))
		}
	default:
		return nil, Faultf("the ingress-exposure probe has no reading on %s yet, it needs Application Gateway for Containers", NameOf(f.Cloud))
	}
	addr, err := addressOf(f, ing)
	if err != nil {
		return nil, err
	}
	out["address"] = addr
	if out["exposure"] == "internal" && addr == "public" {
		return nil, Faultf("the Ingress reads internal but its address is public")
	}
	if out["exposure"] == "external" && addr == "private" {
		return nil, Faultf("the Ingress reads external but its address is private")
	}
	return out, nil
}

// normalizeIngressClass takes a fact about an Ingress and the cluster's IngressClasses and says whether its class exists and its controller
func normalizeIngressClass(f Fact) (map[string]string, error) {
	var ing kubeObject
	if err := decode(f, "ingress", &ing); err != nil {
		return nil, err
	}
	var list struct {
		Items []kubeObject `json:"items"`
	}
	if err := decode(f, "ingressclasses", &list); err != nil {
		return nil, err
	}
	name := ""
	if ing.Spec.IngressClassName != nil {
		name = *ing.Spec.IngressClassName
	}
	if name == "" {
		name = ing.Metadata.Annotations["kubernetes.io/ingress.class"]
	}
	for _, c := range list.Items {
		if c.Metadata.Name == name {
			return map[string]string{"class_exists": "true", "controller": c.Spec.Controller}, nil
		}
	}
	return map[string]string{"class_exists": "false", "controller": "none"}, nil
}

// normalizeKindServed takes a fact about the cluster's discovery and a server-side dry-run, and says whether the cluster serves the kind
// discovery is the API server's own list of what it serves, the list kubectl's no-match error comes from, so a kind it doesnt list isnt served,
// and the dry-run of a kind it lists must have run, or been refused by a webhook, which means served, any other failure is an error, never a pass
func normalizeKindServed(f Fact) (map[string]string, error) {
	var kinds []struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Served     *bool  `json:"served"`
	}
	if err := decode(f, "discovery", &kinds); err != nil {
		return nil, err
	}
	if len(kinds) == 0 {
		return nil, Faultf("the kind-served probe's discovery names no kind")
	}
	for _, k := range kinds {
		if k.Served == nil {
			return nil, Faultf("the kind-served probe's discovery of %s %s says neither served nor not", NameOf(k.APIVersion), NameOf(k.Kind))
		}
		if !*k.Served {
			return map[string]string{"served": must("kind-served", "*", "served", "kind not in discovery")}, nil
		}
	}
	var exit int
	var output string
	if err := decode(f, "dry_run_exit", &exit); err != nil {
		return nil, err
	}
	if err := decode(f, "dry_run_output", &output); err != nil {
		return nil, err
	}
	if exit == 0 {
		return map[string]string{"served": "true"}, nil
	}
	// an admission webhook that refused the object means the API server served its kind and passed it on
	if strings.Contains(output, "admission webhook") && strings.Contains(output, "denied the request") {
		return map[string]string{"served": "true"}, nil
	}
	return nil, Faultf("discovery lists the kind but the dry-run failed, dry_run_output in the fact file says why")
}

// normalizeFinalizer takes a fact about a delete and says whether the object stayed, held by its finalizer
func normalizeFinalizer(f Fact) (map[string]string, error) {
	var present bool
	if err := decode(f, "present_after_delete", &present); err != nil {
		return nil, err
	}
	if present {
		return map[string]string{"stuck": must("finalizer", "*", "stuck", "present after delete")}, nil
	}
	return map[string]string{"stuck": "false"}, nil
}

// normalizePlatform takes a fact about the cluster from its cloud's API and gives back its platform and variant
func normalizePlatform(f Fact) (map[string]string, error) {
	switch f.Cloud {
	case "aws":
		var c struct {
			Cluster struct {
				ComputeConfig *struct {
					Enabled bool `json:"enabled"`
				} `json:"computeConfig"`
			} `json:"cluster"`
		}
		if err := decode(f, "cluster", &c); err != nil {
			return nil, err
		}
		v := "standard"
		if c.Cluster.ComputeConfig != nil && c.Cluster.ComputeConfig.Enabled {
			v = must("cluster-platform", "aws", "variant", "computeConfig.enabled")
		}
		return map[string]string{"platform": "eks", "variant": v}, nil
	case "azure":
		var c struct {
			NetworkProfile struct {
				NetworkPlugin     string `json:"networkPlugin"`
				NetworkPluginMode string `json:"networkPluginMode"`
			} `json:"networkProfile"`
		}
		if err := decode(f, "cluster", &c); err != nil {
			return nil, err
		}
		// the variant is the network plugin and its mode as AKS names them, no row maps them to a variant name yet
		v := c.NetworkProfile.NetworkPlugin
		if c.NetworkProfile.NetworkPluginMode != "" {
			v += "/" + c.NetworkProfile.NetworkPluginMode
		}
		return map[string]string{"platform": "aks", "variant": v}, nil
	case "gcp":
		var c struct {
			Autopilot struct {
				Enabled bool `json:"enabled"`
			} `json:"autopilot"`
		}
		if err := decode(f, "cluster", &c); err != nil {
			return nil, err
		}
		v := "standard"
		if c.Autopilot.Enabled {
			v = must("cluster-platform", "gcp", "variant", "autopilot.enabled")
		}
		return map[string]string{"platform": "gke", "variant": v}, nil
	}
	return nil, Faultf("cloud %s isnt aws, azure or gcp", NameOf(f.Cloud))
}

// normalizeComponents takes a fact listing the cluster's Deployments and says whether the AWS Load Balancer Controller runs and at which image tag
func normalizeComponents(f Fact) (map[string]string, error) {
	var list struct {
		Items []struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Image string `json:"image"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := decode(f, "deployments", &list); err != nil {
		return nil, err
	}
	for _, d := range list.Items {
		for _, c := range d.Spec.Template.Spec.Containers {
			repo, tag := splitImage(c.Image)
			if repo == "aws-load-balancer-controller" || strings.HasSuffix(repo, "/aws-load-balancer-controller") {
				return map[string]string{"lbc": must("components", "*", "lbc", "aws-load-balancer-controller"), "lbc_version": tag}, nil
			}
		}
	}
	return map[string]string{"lbc": "absent", "lbc_version": "none"}, nil
}

// splitImage takes an image reference and gives back its repository and tag, a registry's port isnt a tag and a digest is left off
// like registry.example:5000/eks/aws-load-balancer-controller:v3.8.0@sha256:... to the repository and v3.8.0
func splitImage(image string) (repo, tag string) {
	ref, _, _ := strings.Cut(image, "@")
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		return ref[:colon], ref[colon+1:]
	}
	return ref, "none"
}

// storageClass is the part of a StorageClass the storage normalizers read
type storageClass struct {
	Metadata struct {
		Name        string            `json:"name"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Provisioner       string            `json:"provisioner"`
	Parameters        map[string]string `json:"parameters"`
	VolumeBindingMode string            `json:"volumeBindingMode"`
}

// claim is the part of a PersistentVolumeClaim the storage normalizers read
type claim struct {
	Metadata struct {
		UID         string            `json:"uid"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		StorageClassName *string `json:"storageClassName"`
		VolumeName       string  `json:"volumeName"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

// className takes a claim and the classes read with it, and gives back the class it names, a class the run applied as RunClass by its own name,
// so a source and a target fact name a class alike, none when it names none
func className(c claim, classes ...storageClass) string {
	if c.Spec.StorageClassName == nil || *c.Spec.StorageClassName == "" {
		return "none"
	}
	for _, sc := range classes {
		if n := sc.Metadata.Annotations[ClassNameKey]; sc.Metadata.Name == *c.Spec.StorageClassName && n != "" {
			return n
		}
	}
	return *c.Spec.StorageClassName
}

// runClass says whether the claim names a class the run applied from the translation, marked with ClassNameKey by gt renamespace
func runClass(c claim, classes []storageClass) bool {
	if c.Spec.StorageClassName == nil {
		return false
	}
	for _, sc := range classes {
		if sc.Metadata.Name == *c.Spec.StorageClassName && sc.Metadata.Annotations[ClassNameKey] != "" {
			return true
		}
	}
	return false
}

// selectedNodeKey is the annotation the scheduler puts on a claim it held for a Pod, once it picks the Pod's node
const selectedNodeKey = "volume.kubernetes.io/selected-node"

// binding takes a claim and its events and says how the cluster bound it, as the cluster shows it, never the class's volumeBindingMode:
// WaitForFirstConsumer for a claim the PV controller holds for a Pod, by its WaitForFirstConsumer or WaitForPodScheduled event, or one bound on the node a Pod was picked for,
// Immediate for one bound or provisioning with no node picked, none when neither shows
func binding(c claim, reasons []string) string {
	picked := c.Metadata.Annotations[selectedNodeKey] != ""
	switch {
	case c.Spec.VolumeName != "" || c.Status.Phase == "Bound":
		if picked {
			return "WaitForFirstConsumer"
		}
		return "Immediate"
	case slices.Contains(reasons, "WaitForFirstConsumer") || slices.Contains(reasons, "WaitForPodScheduled"):
		return "WaitForFirstConsumer"
	case !picked && (slices.Contains(reasons, "Provisioning") || slices.Contains(reasons, "ExternalProvisioning") || slices.Contains(reasons, "ProvisioningSucceeded")):
		return "Immediate"
	}
	return "none"
}

// OtherClass is the binding of a target claim held on a class the run didnt apply from the translation, like one the cluster had,
// so a claim the translation pointed at another class never reads as the translated class's binding
const OtherClass = "on a class not applied from the translation"

// normalizeStorageClass takes a fact about a claim and the cluster's classes and gives back the class the claim names and its fields,
// the classes the cluster marks default, the class a claim naming none is admitted with, and how the cluster bound the claim, by the events about the claim itself, by its uid,
// on a target counted only through a class the run applied from the translation, OtherClass for any other
func normalizeStorageClass(f Fact) (map[string]string, error) {
	var c, admitted claim
	var classes struct {
		Items []storageClass `json:"items"`
	}
	var events struct {
		Items []struct {
			Reason string `json:"reason"`
			UID    string `json:"uid"`
		} `json:"items"`
	}
	if err := decode(f, "claim", &c); err != nil {
		return nil, err
	}
	if err := decode(f, "events", &events); err != nil {
		return nil, err
	}
	// only an event about this claim, by its uid, says how the cluster bound it, one about another object, or a claim of the name before, never does
	var reasons []string
	for _, e := range events.Items {
		if c.Metadata.UID != "" && e.UID == c.Metadata.UID {
			reasons = append(reasons, e.Reason)
		}
	}
	if err := decode(f, "storageclasses", &classes); err != nil {
		return nil, err
	}
	if err := decode(f, "admitted", &admitted); err != nil {
		return nil, err
	}
	out := map[string]string{"claim_class": className(c, classes.Items...), "claim_phase": c.Status.Phase, "class_exists": "false",
		"provisioner": "none", "parameters": "none", "disk_type": "none", "binding_mode": "none", "default_classes": "none", "admitted_class": "none", "binding": binding(c, reasons),
		// nothing is built for a claim no Pod mounts, so what the class says is checked by kubectl and a server-side dry-run only
		"proof": ProofDryRun}
	if out["claim_phase"] == "" {
		return nil, Faultf("the claim has no phase")
	}
	var defaults []string
	for _, sc := range classes.Items {
		for _, k := range defaultClassKeys {
			if sc.Metadata.Annotations[k] == "true" {
				defaults = append(defaults, sc.Metadata.Name)
				break
			}
		}
		if c.Spec.StorageClassName == nil || sc.Metadata.Name != *c.Spec.StorageClassName {
			continue
		}
		p, err := json.Marshal(sc.Parameters)
		if err != nil {
			return nil, err
		}
		out["class_exists"], out["provisioner"], out["parameters"], out["binding_mode"] = "true", sc.Provisioner, string(p), sc.VolumeBindingMode
		if sc.Parameters == nil {
			out["parameters"] = "{}"
		}
		// the disk type each disk driver reads, skuName on Azure Disk and type on EBS and the PD driver, matched without regard to case as the drivers do
		for k, v := range sc.Parameters {
			if lk := strings.ToLower(k); lk == "skuname" || lk == "type" {
				out["disk_type"] = v
			}
		}
	}
	if len(defaults) > 0 {
		slices.Sort(defaults)
		out["default_classes"] = strings.Join(defaults, ",")
	}
	// on a target the binding counts only through the class the run applied from the translation, the one gt renamespace marked with its own name,
	// so a claim held on the cluster's own class, like a gp2 that waits for a Pod too, never passes for the translated class
	if f.Side == "target" && out["binding"] != "none" && !runClass(c, classes.Items) {
		out["binding"] = OtherClass
	}
	if admitted.Spec.StorageClassName != nil && *admitted.Spec.StorageClassName != "" {
		out["admitted_class"] = *admitted.Spec.StorageClassName
	}
	return out, nil
}

// number takes a JSON value, a number or a string of one, and gives it back as a string, none when its null or missing
func number(b json.RawMessage) (string, error) {
	if len(b) == 0 || string(b) == "null" {
		return "none", nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		b = json.RawMessage(s)
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return "", Faultf("a value isnt a number")
	}
	return n.String(), nil
}

// the proof a storage fact says it rests on, printed in results.tsv with the fact
const (
	// ProofDryRun is a fact read with kubectl get and a server-side dry-run, nothing built
	ProofDryRun = "checked by dry-run, not built live"
	// ProofProvisioned is a fact read from a disk the cluster's own CSI driver built
	ProofProvisioned = "provisioned"
)

// provisionedByKey is the annotation the CSI external-provisioner puts on a volume it made, naming its driver
const provisionedByKey = "pv.kubernetes.io/provisioned-by"

// normalizeStorageProvision takes a fact about a claim the runner's consumer Pod mounted and the disk the CSI driver made for it,
// and gives back the claim's class and phase, the Pod's phase, the volume's driver and reclaim policy, the disk's SKU, IOPS, MB/s and zones as Azure shows them,
// the host caching it was attached with, from the node VM's data disks,
// the zone of the Pod's node, and whether the disk was gone after the teardown, none for a value that isnt there
func normalizeStorageProvision(f Fact) (map[string]string, error) {
	if f.Cloud != "azure" {
		return nil, Faultf("the storage-provision probe reads Azure disks only, not %s", NameOf(f.Cloud))
	}
	var c claim
	var sc storageClass
	var pod struct {
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	}
	var pv struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			CSI struct {
				Driver       string `json:"driver"`
				VolumeHandle string `json:"volumeHandle"`
			} `json:"csi"`
			ClaimRef struct {
				UID string `json:"uid"`
			} `json:"claimRef"`
			ReclaimPolicy string `json:"persistentVolumeReclaimPolicy"`
		} `json:"spec"`
	}
	var node struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	var disk struct {
		ID  string `json:"id"`
		Sku struct {
			Name string `json:"name"`
		} `json:"sku"`
		IOPS  json.RawMessage `json:"diskIopsReadWrite"`
		MBps  json.RawMessage `json:"diskMBpsReadWrite"`
		Zones []string        `json:"zones"`
	}
	// the VM of the Pod's node, a scale set instance or a VM, whose data disks say how Azure attached each one
	var vm struct {
		StorageProfile struct {
			DataDisks []struct {
				Caching     string `json:"caching"`
				ManagedDisk struct {
					ID string `json:"id"`
				} `json:"managedDisk"`
			} `json:"dataDisks"`
		} `json:"storageProfile"`
	}
	var td struct {
		DiskAfterDelete string `json:"disk_after_delete"`
	}
	for k, v := range map[string]any{"claim": &c, "class": &sc, "pod": &pod, "pv": &pv, "node": &node, "disk": &disk, "vm": &vm, "teardown": &td} {
		if err := decode(f, k, v); err != nil {
			return nil, err
		}
	}
	if disk.Sku.Name == "" {
		return nil, Faultf("the disk has no SKU")
	}
	// the driver is judged as the CSI provisioner wrote it on the volume it made for this claim, so the volume must be the claim's, by its claimRef uid,
	// provisioned by that driver, by the provisioner's own annotation, and its handle the disk Azure answered for, never a volume of another claim or one made by hand
	if c.Metadata.UID == "" || pv.Spec.ClaimRef.UID != c.Metadata.UID {
		return nil, Faultf("the volume is bound to claim uid %s, not the claim's %s", NameOf(pv.Spec.ClaimRef.UID), NameOf(c.Metadata.UID))
	}
	if by := pv.Metadata.Annotations[provisionedByKey]; by == "" || by != pv.Spec.CSI.Driver {
		return nil, Faultf("the volume's driver %s isnt the one its provisioner wrote, %s is %s", NameOf(pv.Spec.CSI.Driver), provisionedByKey, NameOf(by))
	}
	if disk.ID == "" || !strings.EqualFold(disk.ID, pv.Spec.CSI.VolumeHandle) {
		return nil, Faultf("the disk Azure answered for, %s, isnt the volume's handle %s", NameOf(disk.ID), NameOf(pv.Spec.CSI.VolumeHandle))
	}
	out := map[string]string{"claim_class": className(c, sc), "claim_phase": noneIfEmpty(c.Status.Phase), "pod_phase": noneIfEmpty(pod.Status.Phase),
		"driver": noneIfEmpty(pv.Spec.CSI.Driver), "disk_type": disk.Sku.Name, "caching": "none", "zones": "none",
		"node_zone": noneIfEmpty(node.Metadata.Labels["topology.kubernetes.io/zone"]), "reclaim_policy": noneIfEmpty(pv.Spec.ReclaimPolicy),
		"disk_after_delete": noneIfEmpty(td.DiskAfterDelete), "proof": ProofProvisioned}
	// the host caching Azure attached the disk with, from the node VM's data disk of the disk's own id, never the volume's attributes,
	// which hold the class's cachingMode as the translation wrote it, so reading them would grade SetDrift by its own output
	attached := 0
	for _, d := range vm.StorageProfile.DataDisks {
		if disk.ID != "" && strings.EqualFold(d.ManagedDisk.ID, disk.ID) {
			out["caching"], attached = noneIfEmpty(d.Caching), attached+1
		}
	}
	if attached != 1 {
		return nil, Faultf("the disk %s is attached %d times to the Pod's node, by its VM's data disks, not once", NameOf(disk.ID), attached)
	}
	if len(disk.Zones) > 0 {
		z := slices.Clone(disk.Zones)
		slices.Sort(z)
		out["zones"] = strings.Join(z, ",")
	}
	var err error
	if out["iops"], err = number(disk.IOPS); err != nil {
		return nil, Within(err, "iops")
	}
	if out["throughput"], err = number(disk.MBps); err != nil {
		return nil, Within(err, "throughput")
	}
	return out, nil
}

// noneIfEmpty gives back a value read from the cluster or the cloud, none when theres none
func noneIfEmpty(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
