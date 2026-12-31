// tests the export command itself, its flags, the output directory prompt, the snapshot files and the kubeconfig reading it relies on
// what the export writes is tested elsewhere, in the corpus and the kustomize emitter tests

package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a missing or empty output directory is used as is, and a non-empty one needs --force and then a yes or --yes
func TestConfirmReplace(t *testing.T) {
	empty := t.TempDir()
	// a directory holding an earlier export of prod, one file
	full := t.TempDir()
	if err := os.MkdirAll(filepath.Join(full, "clusters", "prod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, "clusters", "prod", "kustomization.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name                    string
		dir                     string
		cluster                 string
		other                   string
		force, yes, interactive bool
		answer                  string
		ok                      bool
		says                    string
	}{
		{name: "empty directory", dir: empty, cluster: "prod", ok: true},
		{name: "missing directory", dir: filepath.Join(empty, "new"), cluster: "prod", ok: true},
		{name: "not empty, no --force", dir: full, cluster: "prod", interactive: true, answer: "y\n", says: "--force"},
		{name: "--force, answered yes", dir: full, cluster: "prod", force: true, interactive: true, answer: "y\n", ok: true, says: "1 file) will be deleted"},
		{name: "--force, answered no", dir: full, cluster: "prod", force: true, interactive: true, answer: "n\n", says: "cancelled"},
		{name: "--force, no answer", dir: full, cluster: "prod", force: true, interactive: true, says: "cancelled"},
		{name: "--force, not interactive", dir: full, cluster: "prod", force: true, says: "--yes"},
		{name: "--force --yes", dir: full, cluster: "prod", force: true, yes: true, ok: true, says: "will be deleted"},
		// not empty, but it holds no earlier export of this cluster, only another one
		{name: "--force, another cluster", dir: full, cluster: "staging", force: true, yes: true, ok: true, says: "no existing file is deleted"},
		{name: "--force, a different cluster's export, answered yes", dir: full, cluster: "prod", other: "arn:aws:eks:us-west-2:222222222222:cluster/prod", force: true, interactive: true, answer: "y\n", ok: true, says: "holds the export of a different cluster, arn:aws:eks:us-west-2:222222222222:cluster/prod"},
		{name: "--force --yes, a different cluster's export", dir: full, cluster: "prod", other: "arn:aws:eks:us-west-2:222222222222:cluster/prod", force: true, yes: true, says: "--yes does not replace another cluster's export"},
	} {
		var out bytes.Buffer
		// invoking confirmReplace on each case, its defined in export.go
		err := confirmReplace(c.dir, c.cluster, c.other, c.force, c.yes, c.interactive, strings.NewReader(c.answer), &out)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
		// checking the message in the output or the error, whichever said it
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		if !strings.Contains(text, c.says) {
			t.Errorf("%s: %q does not say %q", c.name, text, c.says)
		}
	}
}

// check that an earlier export of a different EKS cluster under the same name is told apart by its ARN, the same cluster is not, and a directory source never is
func TestOtherCluster(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "clusters", "prod")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	// an earlier export of prod in us-west-2
	west := "arn:aws:eks:us-west-2:222222222222:cluster/prod"
	if err := os.WriteFile(filepath.Join(root, kustomize.ExportInfoFile), []byte("cluster: prod\nproviderId: "+west+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// cluster takes an ARN and builds a cluster source named prod with it
	cluster := func(arn string) *source {
		return &source{collector: &collect.ClusterCollector{}, cluster: &snapshotv1alpha1.Cluster{Name: "prod", ProviderId: arn}}
	}
	// invoking otherCluster for prod in another region, the same cluster, a directory source and an output without an export, its defined in export.go
	if got := otherCluster(context.Background(), dir, cluster("arn:aws:eks:us-east-1:111111111111:cluster/prod")); got != west {
		t.Errorf("another cluster: got %q, want %q", got, west)
	}
	if got := otherCluster(context.Background(), dir, cluster(west)); got != "" {
		t.Errorf("the same cluster: got %q", got)
	}
	files := &source{collector: collect.FileSource{Dir: dir}, cluster: &snapshotv1alpha1.Cluster{Name: "prod"}}
	if got := otherCluster(context.Background(), dir, files); got != "" {
		t.Errorf("a directory source: got %q", got)
	}
	if got := otherCluster(context.Background(), t.TempDir(), cluster(west)); got != "" {
		t.Errorf("no earlier export: got %q", got)
	}
}

// check that the EKS cluster name, region and profile are read from the exec args aws eks update-kubeconfig writes, from a cluster arn and from the server address
func TestEKSFromKubeconfig(t *testing.T) {
	// invoking eksExec on the args aws eks update-kubeconfig writes, its defined in kubeconfig.go
	name, region, profile := eksExec("aws", []string{"--region", "us-east-2", "eks", "get-token", "--cluster-name", "e2e"},
		[]clientcmdapi.ExecEnvVar{{Name: "AWS_PROFILE", Value: "setdrift"}})
	if name != "e2e" || region != "us-east-2" || profile != "setdrift" {
		t.Errorf("eksExec = %s %s %s, want e2e us-east-2 setdrift", name, region, profile)
	}
	// checking that a plugin other than aws is left alone
	if n, _, _ := eksExec("kubelogin", []string{"--cluster-name", "x"}, nil); n != "" {
		t.Error("non-aws exec read")
	}
	// aws.exe by path, --flag=value, and --profile winning over AWS_PROFILE
	name, region, profile = eksExec("/opt/aws/aws.exe", []string{"eks", "get-token", "--cluster-name=e2e", "--region=eu-west-1", "--profile", "flag"},
		[]clientcmdapi.ExecEnvVar{{Name: "AWS_PROFILE", Value: "env"}})
	if name != "e2e" || region != "eu-west-1" || profile != "flag" {
		t.Errorf("eksExec = %s %s %s, want e2e eu-west-1 flag", name, region, profile)
	}
	// invoking eksARN on cluster ARNs in each partition and on other names, its defined in kubeconfig.go
	for arn, want := range map[string]string{
		"arn:aws:eks:us-east-2:111122223333:cluster/e2e":            "us-east-2/e2e",
		"arn:aws-cn:eks:cn-north-1:111122223333:cluster/e2e":        "cn-north-1/e2e",
		"arn:aws-us-gov:eks:us-gov-west-1:111122223333:cluster/e2e": "us-gov-west-1/e2e",
		"arn:aws:iam::111122223333:role/e2e":                        "",
		"kind-e2e":                                                  "",
	} {
		region, name, ok := eksARN(arn)
		if got := region + "/" + name; (ok && got != want) || (!ok && want != "") {
			t.Errorf("eksARN(%s) = %q, %v; want %q", arn, got, ok, want)
		}
	}
	// invoking eksServerRegion on EKS addresses, with and without a port, and another address, its defined in kubeconfig.go
	for host, want := range map[string]string{
		"https://ABCDEF.gr7.us-east-2.eks.amazonaws.com":     "us-east-2",
		"https://ABCDEF.yl4.eu-west-1.eks.amazonaws.com:443": "eu-west-1",
		"https://127.0.0.1:6443":                             "",
	} {
		if got := eksServerRegion(host); got != want {
			t.Errorf("eksServerRegion(%s) = %q, want %q", host, got, want)
		}
	}
}

// check that loadConfig reads the context, namespace, EKS details and client settings from a kubeconfig file without contacting anything
func TestLoadConfig(t *testing.T) {
	// a kubeconfig with an EKS context named by its ARN, using aws get-token for another cluster, and an alias using a token
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- {name: eks, cluster: {server: "https://ABCDEF.gr7.ap-south-1.eks.amazonaws.com"}}
users:
- name: aws
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: aws
      args: [eks, get-token, --cluster-name, other, --region, eu-west-1, --profile, team]
- {name: token, user: {token: x}}
contexts:
- {name: "arn:aws:eks:us-east-2:111122223333:cluster/prod", context: {cluster: eks, user: aws, namespace: payments}}
- {name: alias, context: {cluster: eks, user: token}}
current-context: "arn:aws:eks:us-east-2:111122223333:cluster/prod"
`), 0o600); err != nil {
		t.Fatal(err)
	}

	// no --context, so the current context
	kc, err := loadConfig(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if kc.name != "arn:aws:eks:us-east-2:111122223333:cluster/prod" || kc.namespace != "payments" {
		t.Errorf("current context: name %q namespace %q", kc.name, kc.namespace)
	}
	// checking that the ARN wins over the exec args for the name and region, and the profile comes from the args
	if kc.eksName != "prod" || kc.eksRegion != "us-east-2" || kc.awsProfile != "team" {
		t.Errorf("ARN over exec args: %s %s %s", kc.eksName, kc.eksRegion, kc.awsProfile)
	}
	// checking the client settings loadConfig tunes
	if kc.config.QPS != 50 || !strings.HasPrefix(kc.config.UserAgent, "setdrift/") {
		t.Errorf("client settings: QPS %v, user agent %q", kc.config.QPS, kc.config.UserAgent)
	}

	// --context alias, no namespace set (not "default"), and the region comes from the server address
	kc, err = loadConfig(path, "alias")
	if err != nil {
		t.Fatal(err)
	}
	if kc.namespace != "" || kc.eksName != "" || kc.eksRegion != "ap-south-1" {
		t.Errorf("alias: namespace %q name %q region %q", kc.namespace, kc.eksName, kc.eksRegion)
	}
}

// check that --from-dir rejects every flag about reading a cluster or AWS, and still takes --cluster-name
func TestFromDirRejectsClusterFlags(t *testing.T) {
	in := corpusInput
	cases := map[string][]string{
		"--kubeconfig":           {"--kubeconfig", "x"},
		"--context":              {"--context", "x"},
		"--namespace":            {"-n", "payments"},
		"--full-list":            {"--full-list"},
		"--cloud":                {"--cloud"},
		"--cloud-cluster":        {"--cloud-cluster", "x"},
		"--cloud-location":       {"--cloud-location", "us-east-2"},
		"--cloud-project":        {"--cloud-project", "acme-prod"},
		"--cloud-resource-group": {"--cloud-resource-group", "acme-prod"},
		"--aws":                  {"--aws"},
		"--aws-cluster":          {"--aws-cluster", "x"},
		"--aws-region":           {"--aws-region", "us-east-2"},
	}
	// checking that the cases cover every flag in clusterOnlyFlags, so a new one gets a case
	if len(cases) != len(clusterOnlyFlags) {
		t.Fatalf("test covers %d flags, clusterOnlyFlags has %d", len(cases), len(clusterOnlyFlags))
	}
	// running export --from-dir with each flag, the error must name both
	for flag, args := range cases {
		root := newRootCmd()
		root.SetArgs(append([]string{"export", "--from-dir", in, "-o", t.TempDir()}, args...))
		root.SetOut(&bytes.Buffer{})
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), flag) || !strings.Contains(err.Error(), "--from-dir") {
			t.Errorf("%v: got error %v, want one naming %s and --from-dir", args, err, flag)
		}
	}

	// checking that --cluster-name still works with --from-dir
	root := newRootCmd()
	root.SetArgs([]string{"export", "--from-dir", in, "--cluster-name", "test", "-o", t.TempDir()})
	root.SetOut(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatalf("--from-dir with --cluster-name: %v", err)
	}
}

// check that hook Jobs a directory holds are left out and the README says so, those with no namespace counted in default where --from-dir puts them, shaped on the corpus' argocd-sync-waves set and ingress-nginx's admission hooks
func TestFromDirHooksInReadme(t *testing.T) {
	in := t.TempDir()
	manifests := `apiVersion: v1
kind: ConfigMap
metadata: {name: settings, namespace: shop}
data: {mode: live}
---
apiVersion: batch/v1
kind: Job
metadata:
  name: slack-notification
  annotations: {argocd.argoproj.io/hook: PostSync}
spec: {template: {spec: {restartPolicy: Never, containers: [{name: s, image: curlimages/curl}]}}}
---
apiVersion: batch/v1
kind: Job
metadata:
  name: maint-page-up
  annotations: {argocd.argoproj.io/hook: Sync, argocd.argoproj.io/sync-wave: "1"}
spec: {template: {spec: {restartPolicy: Never, containers: [{name: page-up, image: alpine:latest}]}}}
---
apiVersion: batch/v1
kind: Job
metadata:
  name: ingress-nginx-admission-create
  namespace: ingress-nginx
  annotations: {helm.sh/hook: "pre-install,pre-upgrade"}
spec: {template: {spec: {restartPolicy: OnFailure, containers: [{name: create, image: registry.k8s.io/ingress-nginx/kube-webhook-certgen:v1.5.2}]}}}
`
	if err := os.WriteFile(filepath.Join(in, "manifests.yaml"), []byte(manifests), 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	root := newRootCmd()
	root.SetArgs([]string{"export", "--from-dir", in, "--cluster-name", "test", "-o", out})
	root.SetOut(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(out, "clusters", "test", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	// checking the README names the hooks left out, per namespace
	for _, want := range []string{
		"**Hooks left out.**",
		`- 2 Helm or Argo CD hooks (Pods, Jobs and Workflows) in namespace "default" were not exported`,
		`- 1 Helm or Argo CD hook (Pod, Job or Workflow) in namespace "ingress-nginx" was not exported`,
	} {
		// checking if the line is missing
		if !strings.Contains(string(readme), want) {
			t.Errorf("README lacks %q:\n%s", want, readme)
		}
	}
}

// check that bad flag values fail before anything is read or written
func TestBadFlagsFailBeforeReading(t *testing.T) {
	for _, c := range []struct {
		flag string
		args []string
	}{
		{"--external-secrets", []string{"--external-secrets", "vault"}},
		{"--secret-store-kind", []string{"--secret-store-kind", "Store"}},
		{"--secret-key-template", []string{"--secret-key-template", "{{.Name"}},
		// an unknown field only fails when the template runs
		{"--secret-key-template", []string{"--secret-key-template", "{{.Namespce}}/{{.Name}}"}},
		// --external-secrets none would ignore these, so it rejects them, even valid values
		{"--secret-store", []string{"--external-secrets", "none", "--secret-store", "vault"}},
		{"--secret-store-kind", []string{"--external-secrets", "none", "--secret-store-kind", "SecretStore"}},
		{"--secret-key-template", []string{"--external-secrets", "none", "--secret-key-template", "{{.Name}}"}},
		{"--helm-repos", []string{"--helm-repos", filepath.Join("no", "such", "helm-repos.yaml")}},
	} {
		flag, args := c.flag, c.args
		out := filepath.Join(t.TempDir(), "out")
		// reading from a directory that doesnt exist, so an error naming the flag shows the flag was checked first
		root := newRootCmd()
		root.SetArgs(append([]string{"export", "--from-dir", filepath.Join(t.TempDir(), "missing"), "-o", out}, args...))
		root.SetOut(&bytes.Buffer{})
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), flag) {
			t.Errorf("%v: got error %v, want one naming %s", args, err, flag)
		}
		// checking that the output directory was never created
		if _, statErr := os.Stat(out); statErr == nil {
			t.Errorf("%v: output directory was created", args)
		}
	}
}

// check that snapshot files are private to their owner, even when they replace a looser existing file
func TestSnapshotFilesArePrivate(t *testing.T) {
	// checking if its windows, if so the test is skipped since the mode bits dont apply
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
	dir := t.TempDir()
	pb, js := filepath.Join(dir, "snap.pb"), filepath.Join(dir, "snap.json")
	// an existing snapshot readable by everyone, which the export replaces
	if err := os.WriteFile(pb, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := newRootCmd()
	root.SetArgs([]string{"export", "--from-dir", corpusInput,
		"-o", filepath.Join(dir, "out"), "--snapshot", pb, "--snapshot-json", js, "--force", "--yes"})
	root.SetOut(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	// checking that both files are 0600
	for _, f := range []string{pb, js} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o600 {
			t.Errorf("%s: mode %o, want 600", filepath.Base(f), got)
		}
	}
}

// check that --cloud on EKS fails on bad AWS credentials before the cluster read and before the output directory is touched
// the old --aws flags and a context named by an EKS ARN both say its EKS without reaching the cluster
func TestAWSCheckedBeforeReading(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: u, user: {token: x}}]
contexts:
- {name: k, context: {cluster: c, user: u}}
- {name: "arn:aws:eks:us-east-2:111122223333:cluster/prod", context: {cluster: c, user: u}}
current-context: k
`), 0o600); err != nil {
		t.Fatal(err)
	}
	// pointing the AWS SDK at empty config files and a profile that doesnt exist, so loading the AWS credentials fails on the profile
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", empty)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", empty)
	t.Setenv("AWS_PROFILE", "setdrift-test-no-such-profile")

	// trying the old --aws flags, and --cloud with a context named by an EKS ARN
	for _, args := range [][]string{
		{"--aws", "--aws-cluster", "x", "--aws-region", "us-east-2"},
		{"--context", "arn:aws:eks:us-east-2:111122223333:cluster/prod", "--cloud"},
	} {
		out := filepath.Join(dir, "out")
		root := newRootCmd()
		root.SetArgs(append([]string{"export", "--kubeconfig", kubeconfig, "-o", out}, args...))
		root.SetOut(&bytes.Buffer{})
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--cloud") || !strings.Contains(err.Error(), "profile") {
			t.Errorf("%v: got error %v, want the AWS profile error from --cloud", args, err)
		}
		// checking that the output directory was never created
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%v: output directory was created", args)
		}
	}
}

// check that --helm-repos fills in the repository of the release it names in RESTORE.md, and warns about release entries no release matches but not about chart entries, since a shared file names charts other clusters run
func TestHelmRepos(t *testing.T) {
	dir := t.TempDir()
	// a release in the corpus, a release thats not, and a chart no release uses
	repos := filepath.Join(dir, "helm-repos.yaml")
	if err := os.WriteFile(repos, []byte("shop/web-config: https://charts.example.com\nshop/gone: https://other.example.com\nnot-in-this-cluster: https://other.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	var stderr bytes.Buffer
	root := newRootCmd()
	root.SetArgs([]string{"export", "--from-dir", corpusInput,
		"--cluster-name", "test", "-o", out, "--helm-repos", repos})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&stderr)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	restore, err := os.ReadFile(filepath.Join(out, "clusters", "test", "RESTORE.md"))
	if err != nil {
		t.Fatal(err)
	}
	// checking that RESTORE.md has the repository in the install command and no placeholder left
	if !strings.Contains(string(restore), "install web-config '<chart>' --repo https://charts.example.com ") {
		t.Errorf("RESTORE.md has no install command with the repository:\n%s", restore)
	}
	if strings.Contains(string(restore), "<repo>/") {
		t.Error("RESTORE.md still has a <repo> placeholder")
	}
	// checking that only the unmatched release entry is warned about
	if !strings.Contains(stderr.String(), "shop/gone") || strings.Contains(stderr.String(), "not-in-this-cluster") {
		t.Errorf("want a warning about shop/gone only: %q", stderr.String())
	}
}

// check that the summary counts the ExternalSecrets written, Secrets with values to supply, not those whose only values a controller generates
func TestSummaryCountsExternalSecrets(t *testing.T) {
	// secret takes a name and a redaction reason and builds a redacted Secret in shop
	secret := func(name string, reason snapshotv1alpha1.RedactionReason) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: "shop", Name: name,
			Redactions: []*snapshotv1alpha1.Redaction{{Path: "data.k", Reason: reason}}}
	}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{
		secret("db", snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE),
		secret("webhook-cert", snapshotv1alpha1.RedactionReason_REDACTION_REASON_GENERATED_VALUE),
	}}
	var out bytes.Buffer
	// invoking printSummary with ExternalSecrets on, its defined in summary.go
	printSummary(&out, s, "out", false, true)
	if !strings.Contains(out.String(), "1 ExternalSecret for the redacted Secrets is in external-secrets/") {
		t.Errorf("summary:\n%s", out.String())
	}
}

// check that the summary counts resources under each manager's display name, Argo CD and Unmanaged rather than the ids argo_cd and unmanaged
func TestSummaryManagerNames(t *testing.T) {
	// res takes a name and a source and builds a ConfigMap in shop from it
	res := func(name string, src snapshotv1alpha1.Source) *snapshotv1alpha1.Resource {
		return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: name,
			Provenance: &snapshotv1alpha1.Provenance{Source: src}}
	}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{
		res("web", snapshotv1alpha1.Source_SOURCE_UNMANAGED),
		res("orders", snapshotv1alpha1.Source_SOURCE_ARGO_CD),
		res("cart", snapshotv1alpha1.Source_SOURCE_CI_CD),
		res("stock", snapshotv1alpha1.Source_SOURCE_CONFIG_SYNC),
	}}
	var out bytes.Buffer
	// invoking printSummary, its defined in summary.go
	printSummary(&out, s, "out", false, false)
	got := out.String()
	for _, want := range []string{"  Unmanaged  1\n", "  Argo CD    1\n", "  CI/CD      1  (", "  Config Sync 1\n"} {
		// checking if the line is missing
		if !strings.Contains(got, want) {
			t.Errorf("summary lacks %q:\n%s", want, got)
		}
	}
	// checking if a raw id is left
	if strings.Contains(got, "argo_cd") || strings.Contains(got, "unmanaged ") || strings.Contains(got, "config_sync") {
		t.Errorf("summary prints a raw id:\n%s", got)
	}
}

// check that the summary's findings count leaves out those on the platform's own objects no one can act on, and counts an edit to one
func TestSummaryCountsShownFindings(t *testing.T) {
	gke := &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM, Manager: "gke"}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "apps/v1", Kind: "DaemonSet", Namespace: "kube-system", Name: "fluentbit-gke", Provenance: gke,
			Findings: []*snapshotv1alpha1.Finding{{Code: "SECRET_IN_MANIFEST"}}},
		{ApiVersion: "monitoring.googleapis.com/v1", Kind: "OperatorConfig", Namespace: "gmp-public", Name: "config", Provenance: gke,
			Findings: []*snapshotv1alpha1.Finding{{Code: "PLATFORM_OBJECT_CHANGED"}}},
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "api", Provenance: &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
			Findings: []*snapshotv1alpha1.Finding{{Code: "SECRET_IN_MANIFEST"}}},
	}}
	var out bytes.Buffer
	// invoking printSummary, its defined in summary.go
	printSummary(&out, s, "out", false, false)
	// checking that the edited OperatorConfig and the user's Deployment are counted, GKE's DaemonSet isnt
	if !strings.Contains(out.String(), "0 redactions, 2 findings;") {
		t.Errorf("summary:\n%s", out.String())
	}
}

// check that the summary names the node roles left out of aws-auth, and says when aws-auth itself was left out
func TestSummaryAWSAuthNodeRoles(t *testing.T) {
	// summary takes aws-auth's data, as JSON, and gives back the summary of an export of it with two node roles left out
	summary := func(data string) string {
		return awsAuthSummary(data, &snapshotv1alpha1.Finding{Code: "AWS_AUTH_NODE_ROLES_DROPPED", Names: []string{"acme-shop-fargate", "acme-shop-nodes"}})
	}
	want := "\nNode role mappings left out of ConfigMap kube-system/aws-auth (RESTORE.md says how to map the new cluster's nodes):\n  acme-shop-fargate, acme-shop-nodes\n"
	if got := summary(`,"data":{"mapRoles":"- rolearn: x"}`); !strings.Contains(got, want) || strings.Contains(got, "leaves it out") {
		t.Errorf("summary:\n%s", got)
	}
	if got := summary(""); !strings.Contains(got, want+"  aws-auth held nothing else, so the export leaves it out.\n") {
		t.Errorf("summary of an empty aws-auth:\n%s", got)
	}
	// checking that an aws-auth without the finding gets no node role block
	if got := awsAuthSummary(`,"data":{"mapRoles":"- rolearn: x"}`); strings.Contains(got, "Node role mappings") {
		t.Errorf("summary of an aws-auth without the finding:\n%s", got)
	}
}

// check that the summary says when aws-auth was kept as written for a mapRoles it couldnt read, and says nothing without the finding or on a Platform aws-auth
func TestSummaryAWSAuthRolesUnread(t *testing.T) {
	want := "\nConfigMap kube-system/aws-auth kept as written, since its mapRoles couldn't be read (RESTORE.md says what to look for):\n  Check each mapRoles item by hand before applying.\n"
	unread := &snapshotv1alpha1.Finding{Code: "AWS_AUTH_ROLES_UNREAD"}
	if got := awsAuthSummary(`,"data":{"mapRoles":"- rolearn: x"}`, unread); !strings.Contains(got, want) {
		t.Errorf("summary:\n%s", got)
	}
	if got := awsAuthSummary(`,"data":{"mapRoles":"- rolearn: x"}`); strings.Contains(got, "kept as written") {
		t.Errorf("summary of an aws-auth without the finding:\n%s", got)
	}
	// checking that a Platform aws-auth carrying the finding gets nothing, as RESTORE.md does
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{{
		ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "aws-auth",
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_PLATFORM},
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"aws-auth","namespace":"kube-system"},"data":{"mapRoles":"- rolearn: x"}}`,
		Findings:     []*snapshotv1alpha1.Finding{unread},
	}}}
	var out bytes.Buffer
	printSummary(&out, s, "out", false, false)
	if strings.Contains(out.String(), "kept as written") {
		t.Errorf("summary of a Platform aws-auth:\n%s", out.String())
	}
}

// awsAuthSummary takes aws-auth's data, as JSON, and its findings, and gives back the summary of an export of it
func awsAuthSummary(data string, findings ...*snapshotv1alpha1.Finding) string {
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{{
		ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "aws-auth",
		Provenance:   &snapshotv1alpha1.Provenance{Source: snapshotv1alpha1.Source_SOURCE_UNMANAGED},
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"aws-auth","namespace":"kube-system"}` + data + `}`,
		Findings:     findings,
	}}}
	var out bytes.Buffer
	// invoking printSummary, its defined in summary.go
	printSummary(&out, s, "out", false, false)
	return out.String()
}

// exportProd takes the test and extra args, and exports the corpus input as cluster prod with them, for the snapshot tests below
func exportProd(t *testing.T, args ...string) error {
	t.Helper()
	// invoking runCmd to run the command, its defined in cmd_test.go
	_, _, err := runCmd(t, append([]string{"export", "--from-dir", corpusInput, "--cluster-name", "prod"}, args...)...)
	return err
}

// snapshotNames takes the test and a directory and lists the files in it, failing the test if it cant be read
func snapshotNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// check that snapshots go to <output>/snapshots/ by default, kept out of git, and each export adds its own
func TestSnapshotsByDefault(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	// invoking setClock to fix the export time, so the snapshot names are known, its defined in cmd_test.go
	setClock(t, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	if err := exportProd(t, "-o", out); err != nil {
		t.Fatal(err)
	}
	// checking that the .pb and the .json were written
	got := snapshotNames(t, filepath.Join(out, "snapshots"))
	// the name is the time, the cluster, the milliseconds and the id's first 4 characters
	name := regexp.MustCompile(`^2026-11-20T090000Z-prod-000-[0-9a-f]{4}\.(json|pb)$`)
	if len(got) != 2 || !name.MatchString(got[0]) || !name.MatchString(got[1]) || !strings.HasSuffix(got[0], ".json") {
		t.Errorf("snapshots = %v", got)
	}
	// checking that the .gitignore keeps them out of git
	ignore, err := os.ReadFile(filepath.Join(out, ".gitignore"))
	if err != nil || !strings.Contains(string(ignore), "\n/snapshots/\n") {
		t.Errorf(".gitignore = %q, %v", ignore, err)
	}
	// exporting again keeps the earlier snapshots, and the .gitignore line only once
	setClock(t, time.Date(2026, 11, 20, 9, 0, 1, 0, time.UTC))
	if err := exportProd(t, "-o", out, "--force", "--yes"); err != nil {
		t.Fatal(err)
	}
	if got := snapshotNames(t, filepath.Join(out, "snapshots")); len(got) != 4 {
		t.Errorf("after a second export: %v", got)
	}
	if ignore, err = os.ReadFile(filepath.Join(out, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(ignore), "/snapshots/") != 1 {
		t.Errorf(".gitignore after a second export:\n%s", ignore)
	}
}

// check that two exports in the same second each keep their own snapshot, and each export's .setdrift-export names its own, the chaos hunt's CH-4
// before, both were named for the second, so the second export replaced the first's snapshot with --force
func TestSnapshotsSameSecond(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	// invoking setClock to fix the export time, both exports run in the same second, its defined in cmd_test.go
	setClock(t, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	if err := exportProd(t, "-o", out); err != nil {
		t.Fatal(err)
	}
	info1, err := kustomize.ReadExportInfo(kustomize.ClusterDir(out, "prod"))
	if err != nil || info1 == nil {
		t.Fatal(info1, err)
	}
	if err := exportProd(t, "-o", out, "--force", "--yes"); err != nil {
		t.Fatal(err)
	}
	info2, err := kustomize.ReadExportInfo(kustomize.ClusterDir(out, "prod"))
	if err != nil || info2 == nil {
		t.Fatal(info2, err)
	}
	// checking both exports' snapshots are there, a .pb and a .json each
	if got := snapshotNames(t, filepath.Join(out, "snapshots")); len(got) != 4 {
		t.Errorf("two exports in one second left %v", got)
	}
	// checking each export named its own snapshot, and the second's is the one the export now reads
	if info1.Snapshot == "" || info1.Snapshot == info2.Snapshot || info2.SnapshotID == "" {
		t.Errorf("snapshot names: first %q, second %q (id %q)", info1.Snapshot, info2.Snapshot, info2.SnapshotID)
	}
	path, s := kustomize.ExportSnapshot(out, info2)
	if filepath.Base(path) != info2.Snapshot || s.GetId() != info2.SnapshotID {
		t.Errorf("ExportSnapshot = %s, id %s, want %s, id %s", path, s.GetId(), info2.Snapshot, info2.SnapshotID)
	}
}

// check that an existing .gitignore gets the snapshots line appended, on a line of its own
func TestSnapshotsGitignoreAppended(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// a .gitignore whose last line has no newline
	if err := os.WriteFile(filepath.Join(out, ".gitignore"), []byte("*.tmp"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exportProd(t, "-o", out, "--force", "--yes"); err != nil {
		t.Fatal(err)
	}
	ignore, err := os.ReadFile(filepath.Join(out, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	// checking that the old line is kept and the snapshots line comes after it on its own
	if !strings.HasPrefix(string(ignore), "*.tmp\n") || !strings.HasSuffix(string(ignore), "/snapshots/\n") {
		t.Errorf(".gitignore = %q", ignore)
	}
}

// check that --snapshot and --snapshot-json take a file or a directory, and a bad path fails before anything is read
func TestSnapshotFlags(t *testing.T) {
	dir := t.TempDir()
	// pointing HOME inside dir, so ~ resolves to a known directory
	t.Setenv("HOME", filepath.Join(dir, "home"))
	if err := os.MkdirAll(filepath.Join(dir, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(dir, "existing.pb")
	if err := os.WriteFile(existing, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		// want is the snapshot file written, relative to dir, or wantErr the error expected instead
		want, wantErr string
	}{
		{"a file name", []string{"--snapshot", filepath.Join(dir, "foo")}, "foo", ""},
		{"any extension", []string{"--snapshot", filepath.Join(dir, "file.txt")}, "file.txt", ""},
		{"a directory", []string{"--snapshot", dir}, "*-prod-*.pb", ""},
		{"a new directory", []string{"--snapshot", filepath.Join(dir, "new") + "/"}, "new/*-prod-*.pb", ""},
		{"a missing parent", []string{"--snapshot", filepath.Join(dir, "a", "b", "snap.pb")}, "a/b/snap.pb", ""},
		{"~ unexpanded", []string{"--snapshot=~/"}, "home/*-prod-*.pb", ""},
		{"an existing file", []string{"--snapshot", existing}, "", "the file exists; pass --force"},
		{"the same file twice", []string{"--snapshot", filepath.Join(dir, "x"), "--snapshot-json", filepath.Join(dir, "x")}, "", "both name"},
		{"--no-snapshot with a path", []string{"--no-snapshot", "--snapshot", filepath.Join(dir, "y")}, "", "cannot be used with --snapshot"},
	} {
		out := filepath.Join(t.TempDir(), "out")
		err := exportProd(t, append([]string{"-o", out}, c.args...)...)
		// checking if the case expects an error, if so it must say so and the export must not be written
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
			}
			// the path is checked before the read, so the output directory was never created
			if _, statErr := os.Stat(out); statErr == nil {
				t.Errorf("%s: the export was written before the path was refused", c.name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		// checking that the snapshot file landed where the case says
		matches, err := filepath.Glob(filepath.Join(dir, c.want))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			t.Errorf("%s: no %s", c.name, c.want)
		}
	}
}

// check that --no-snapshot writes no snapshot, and no .gitignore for one
func TestNoSnapshot(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	if err := exportProd(t, "-o", out, "--no-snapshot"); err != nil {
		t.Fatal(err)
	}
	// checking that neither snapshots/ nor a .gitignore was written
	for _, f := range []string{"snapshots", ".gitignore"} {
		if _, err := os.Stat(filepath.Join(out, f)); err == nil {
			t.Errorf("--no-snapshot wrote %s", f)
		}
	}
}

// check that a resource a ci/cd pipeline annotated counts as deployed from git, so its left out of --unmanaged-only and not listed as applied by hand
func TestUnmanagedOnlyLeavesOutCICD(t *testing.T) {
	in := t.TempDir()
	// one ConfigMap a pipeline annotated with its source repo, and one applied by hand
	manifests := `apiVersion: v1
kind: ConfigMap
metadata:
  name: from-ci
  namespace: shop
  annotations: {setdrift.io/source-repo: "https://github.com/acme/shop", setdrift.io/source-revision: "3f2c1a9"}
data: {a: "1"}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: by-hand, namespace: shop}
data: {a: "1"}
`
	if err := os.WriteFile(filepath.Join(in, "cm.yaml"), []byte(manifests), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	var stdout bytes.Buffer
	root := newRootCmd()
	root.SetArgs([]string{"export", "--from-dir", in, "--cluster-name", "prod", "-o", out, "--unmanaged-only", "--no-snapshot"})
	root.SetOut(&stdout)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	// collecting the manifests written under namespaces/, besides the kustomizations
	var written []string
	err := filepath.WalkDir(filepath.Join(out, "clusters", "prod", "namespaces"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// checking if its a manifest, if so its name is collected
		if !d.IsDir() && strings.HasSuffix(p, ".yaml") && filepath.Base(p) != "kustomization.yaml" {
			written = append(written, filepath.Base(p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(written, ",") != "by-hand.yaml" {
		t.Errorf("--unmanaged-only wrote %v, want only by-hand.yaml", written)
	}
	// checking that the summary counts it under ci/cd and doesnt list it as applied by hand
	summary := stdout.String()
	if !strings.Contains(summary, "CI/CD ") || strings.Contains(summary, "from-ci") {
		t.Errorf("summary:\n%s", summary)
	}
}

// check that a --snapshot under ~ ending in a slash names a directory that doesnt exist yet, not a file
func TestSnapshotFileHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for arg, want := range map[string]string{
		"~/snaps/":   filepath.Join(home, "snaps", "x.pb"),
		"~/snaps":    filepath.Join(home, "snaps"),
		"~/":         filepath.Join(home, "x.pb"),
		"./out/new/": filepath.Join("out", "new", "x.pb"),
	} {
		// invoking snapshotFile on each path, its defined in export.go
		got, err := snapshotFile("--snapshot", arg, "def", "x.pb", false)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", arg, got, err, want)
		}
	}
}

// check that an export folder can be read back with --from-dir, its ExternalSecrets, store and platform sets are left out of its Kustomizations on purpose
func TestExportFolderReadsBack(t *testing.T) {
	out, again := t.TempDir(), t.TempDir()
	// the secrets corpus, so the export writes external-secrets/
	in := filepath.Join("..", "..", "testdata", "corpus", "secrets", "input")
	if _, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "rt", "-o", out); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "clusters", "rt", "external-secrets")); err != nil {
		t.Fatalf("the fixture no longer writes external-secrets/: %v", err)
	}
	// exporting the export again, reading its cluster directory as manifests
	if _, stderr, err := runCmd(t, "export", "--from-dir", filepath.Join(out, "clusters", "rt"), "--cluster-name", "rt2", "-o", again); err != nil {
		t.Errorf("reading the export back: %v\n%s", err, stderr)
	}
}

// check that --to translates the export once its written, into the cluster's translations/, and a wrong platform fails before reading
func TestExportTo(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	// invoking runCmd to export the corpus input with --to, its defined in cmd_test.go
	stdout, _, err := runCmd(t, "export", "--from-dir", corpusInput, "--cluster-name", "prod", "-o", out, "--to", "gcp")
	if err != nil {
		t.Fatal(err)
	}
	// checking that the export's summary comes first and the translation's result after it
	if i, j := strings.Index(stdout, "Exported "), strings.Index(stdout, "Translated "); i < 0 || j < i {
		t.Errorf("output:\n%s", stdout)
	}
	// checking that the overlay was written where translate writes it
	if _, err := os.Stat(filepath.Join(out, "clusters", "prod", "translations", "tx2g", "kustomization.yaml")); err != nil {
		t.Errorf("no overlay: %v", err)
	}
	// reading from a directory that doesnt exist, so an error naming --to shows it was checked first
	bad := filepath.Join(t.TempDir(), "out")
	_, _, err = runCmd(t, "export", "--from-dir", filepath.Join(t.TempDir(), "missing"), "-o", bad, "--to", "openshift")
	if err == nil || !strings.Contains(err.Error(), "--to") {
		t.Errorf("got %v, want an error naming --to", err)
	}
	// checking that the output directory was never created
	if _, err := os.Stat(bad); err == nil {
		t.Error("output directory was created")
	}
}

// check that objects being deleted arent counted as exported, the summary says the snapshot kept them (d28's Namespace and Service stuck in deletion)
func TestExportCountsBeingDeleted(t *testing.T) {
	in := t.TempDir()
	manifests := `apiVersion: v1
kind: Namespace
metadata:
  name: shop
  uid: e0000000-0000-0000-0000-000000000001
  deletionTimestamp: "2026-01-01T00:00:00Z"
spec: {finalizers: [kubernetes]}
status: {phase: Terminating}
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  uid: e0000000-0000-0000-0000-000000000002
  deletionTimestamp: "2026-01-01T00:00:00Z"
  finalizers: [service.k8s.aws/resources]
spec:
  type: LoadBalancer
  selector: {app: web}
  ports: [{port: 80, targetPort: 8080}]
`
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(manifests), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	// invoking runCmd to export them, its defined in cmd_test.go
	stdout, stderr, err := runCmd(t, "export", "--from-dir", in, "--cluster-name", "shop-prod", "-o", out)
	if err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	// checking that the count is what was written, and that no source line counts them
	if want := "Exported 0 resources (2 being deleted, kept in the snapshot) from shop-prod"; !strings.Contains(stdout, want) {
		t.Errorf("want %q in:\n%s", want, stdout)
	}
	if strings.Contains(stdout, "Unmanaged") {
		t.Errorf("objects being deleted counted by source:\n%s", stdout)
	}
	// checking that no manifest was written for them
	if _, err := os.Stat(filepath.Join(out, "clusters", "shop-prod", "namespaces", "shop")); !os.IsNotExist(err) {
		t.Errorf("namespaces/shop written: %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
