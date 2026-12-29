// writes RESTORE.md's identity steps, the IAM roles service accounts use (IRSA and Pod Identity), and the aws resources the manifests name

package kustomize

import (
	"fmt"
	"regexp"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/portability"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// awsID matches aws resource ids and arns that tie a manifest to resources outside the cluster
var awsID = regexp.MustCompile(`\b(?:arn:aws[a-z-]*:[a-z0-9-]+:[a-z0-9-]*:[0-9]*:[^\s"',]+|(?:vol|subnet|sg|vpc|fs|fsap|eni|snap|ami|igw|nat|rtb|pl|vpce)-[0-9a-f]{8,17})\b`)

// irsaRole is a service account that names an IAM role (IRSA), by namespace, name and role arn
type irsaRole struct{ ns, sa, role string }

// awsIDRef is an aws id or arn a written manifest names, and where, as the file and line
type awsIDRef struct{ id, where string }

// identity writes the steps for aws IAM roles bound to service accounts, and the aws ids in the manifests
func (d *restoreData) identity(p *playbook) {
	// invoking awsReferences for the roles and ids the manifests name, its defined below
	roles, ids := d.awsReferences()
	aws := d.s.GetInventory().GetAws()
	pods := aws.GetPodIdentityAssociations()
	// checking if theres an EKS playbook and something for it, roles, pod identity associations, or an EKS export taken without --aws
	// otherwise, if service accounts still name roles, a note in RESTORE.md says they get no role off EKS
	if q := d.eksp; q != nil && (len(roles) > 0 || len(pods) > 0 || (d.eks && aws == nil)) {
		q.section("IAM roles for service accounts")
		// checking if there are IRSA roles, if so irsaSteps writes the trust policy changes, its defined below
		if len(roles) > 0 {
			irsaSteps(q, roles, aws.GetOidcIssuer())
		}
		// invoking podIdentitySteps for the pod identity associations, its defined below
		d.podIdentitySteps(q, pods, aws == nil)
	} else if len(roles) > 0 {
		// invoking nonEKSRolesNote to list the roles, its defined below
		nonEKSRolesNote(p, roles)
	}
	// checking if the manifests name aws ids, if so awsIDsStep lists them, its defined below
	if len(ids) > 0 {
		d.awsIDsStep(p, ids)
	}
	// invoking regionBound for the values bound to this cluster's region or account, and regionBoundStep to list them, theyre defined below
	if bound := d.regionBound(); len(bound) > 0 {
		regionBoundStep(p, bound)
	}
}

// boundRef is a value bound to one region or account in a written manifest, and where, as the file and line
type boundRef struct {
	portability.Match
	// the file and line the value is on
	where string
}

// regionBound gives back the values in the written manifests bound to one region or account, by file and line, CRDs and Secrets left out
func (d *restoreData) regionBound() []boundRef {
	var out []boundRef
	// going through what was written, scan found each file's values as it was written
	for _, w := range d.written {
		out = append(out, w.bound...)
	}
	return out
}

// scan reads the yaml written for w line by line and keeps what RESTORE.md lists from it, the values bound to a region or account and the aws ids, so the yaml itself isnt kept
// CRDs are skipped, their schemas show example values, and Secrets have no bound values, they hold placeholders
func (w *writtenFile) scan(doc []byte) {
	r := w.resource
	// invoking isCRD and checking if its a CRD, if so theres nothing to keep, its defined in kustomize.go
	if isCRD(r) {
		return
	}
	secret := r.Kind == "Secret" && r.ApiVersion == "v1"
	// going through the file line by line
	for i, line := range strings.Split(string(doc), "\n") {
		// checking if its the IRSA annotation line, if so its skipped, the IRSA step lists the role with what to change
		if strings.Contains(line, capability.IdentityAnnotation(capability.AWS)) {
			continue
		}
		where := func() string { return fmt.Sprintf("%s:%d", w.path, i+1) }
		// checking if its not a Secret, if so invoking portability.Find for each value on the line bound to a region or account, its defined in pkg/portability/portability.go
		if !secret {
			for _, m := range portability.Find(line) {
				w.bound = append(w.bound, boundRef{m, where()})
			}
		}
		// going through each aws id on the line
		for _, id := range awsID.FindAllString(line, -1) {
			// checking if its bound to a region or account, if so the region-bound step lists it with what its bound to
			if len(portability.Find(id)) > 0 {
				continue
			}
			w.awsIDs = append(w.awsIDs, awsIDRef{id, where()})
		}
	}
}

// regionBoundStep lists the values bound to this cluster's region or account, what each is bound to and where it is
func regionBoundStep(p *playbook, refs []boundRef) {
	p.section("Values bound to a region or account")
	p.printf("**Values bound to a region or account.** They work in this cluster's\n" +
		"region and account. Restoring in another region, account or cloud, give\n" +
		"each its new value before applying (an image copied to the new registry,\n" +
		"a certificate, key or queue made there, the new network's subnets):\n\n")
	p.printf("| Value | Kind | Bound to | Where |\n|---|---|---|---|\n")
	// writing a table row per value and place
	for _, r := range refs {
		p.printf("| `%s` | %s | %s | %s |\n", cell(r.Value), textCell(r.Kind), textCell(r.Bound), textCell(r.where))
	}
	p.printf("\n")
}

// awsReferences gives back the service accounts with an IRSA role, and the aws ids the written manifests name, by file and line
func (d *restoreData) awsReferences() (roles []irsaRole, ids []awsIDRef) {
	seen := map[string]bool{}
	// going through what was written
	for _, w := range d.written {
		r := w.resource
		// checking if its a service account
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			// invoking annotation and checking if it names an IRSA role, its defined in manifest.go
			if arn := annotation(d.manifests.of(r), capability.IdentityAnnotation(capability.AWS)); arn != "" {
				roles = append(roles, irsaRole{r.Namespace, r.Name, arn})
			}
		}
		// going through the aws ids scan found in the file as it was written, its defined above
		for _, ref := range w.awsIDs {
			// checking if this id at this place isnt listed yet
			if !seen[ref.id+ref.where] {
				seen[ref.id+ref.where] = true
				ids = append(ids, ref)
			}
		}
	}
	return roles, ids
}

// irsaSteps writes the commands that make each IRSA role trust the new cluster's oidc provider instead of the source's (oldIssuer)
func irsaSteps(q *playbook, roles []irsaRole, oldIssuer string) {
	oldHost := strings.TrimPrefix(oldIssuer, "https://")
	// checking if the source's issuer isnt known, or cant go on a command line, if so the command gets a placeholder
	// perl would look for an escaped host as it is and find nothing, changing no trust policy and saying nothing, fitsLine is defined in internal/shellmd
	odd := oldHost != "" && !fitsLine(oldHost)
	if oldHost == "" || odd {
		oldHost = placeholderIssuer
	}
	q.printf("**IAM roles for service accounts (IRSA).** These service accounts assume IAM\n" +
		"roles through the cluster's OIDC provider. The new cluster has a different\n" +
		"one, so each role's trust policy must trust it. The commands below replace\n" +
		"the old issuer; to keep the source working too, add a statement instead.\n\n")
	q.printf("| Service account | Role |\n|---|---|\n")
	// writing a table row per service account, cell is defined in internal/shellmd
	for _, r := range roles {
		q.printf("| %s | `%s` |\n", textPath(r.ns, r.sa), cell(r.role))
	}
	q.printf("\n")
	// reading the new cluster's issuer and creating its oidc provider when its missing
	lines := []string{
		`NEW_OIDC=$(aws eks describe-cluster --region "$REGION" --name "$DST_CLUSTER" --query cluster.identity.oidc.issuer --output text | sed 's#^https://##')`,
		`aws iam list-open-id-connect-providers | grep -q "$NEW_OIDC" || aws iam create-open-id-connect-provider --url "https://$NEW_OIDC" --client-id-list sts.amazonaws.com`,
	}
	done := map[string]bool{}
	// building the trust policy update for each role once
	for _, r := range roles {
		name := r.role[strings.LastIndex(r.role, "/")+1:]
		// checking if the role was handled already, several service accounts can share one
		if done[name] {
			continue
		}
		done[name] = true
		// invoking roleFlag and trustFile for the role's flag and file, they keep a role starting with - from reading as an option, theyre defined below
		flag, file := roleFlag(name), trustFile(name)
		// the hosts reach perl through its environment, so no shell expands them
		// perl stops with an error when NEW_OIDC is empty, as when describe-cluster found no cluster, and when the old issuer isn't in the file, so nothing changes silently
		check := `die "NEW_OIDC is empty, check DST_CLUSTER and REGION\n" unless length $ENV{NEW_OIDC};`
		// checking if the issuer got the placeholder, if so perl also stops with an error until its put in
		if oldHost == placeholderIssuer {
			check += fmt.Sprintf(` die "Put the source issuer host in OLD_OIDC first\n" if $ENV{OLD_OIDC} eq "%s";`, placeholderIssuer)
		}
		perl := fmt.Sprintf(`OLD_OIDC=%s NEW_OIDC="$NEW_OIDC" perl -pi -e 'BEGIN { %s } $n += s#\Q$ENV{OLD_OIDC}\E#$ENV{NEW_OIDC}#g; END { die "The old issuer is not in the trust policy\n" unless $n }' %s`,
			shellWord(oldHost), check, file)
		// the policy is only uploaded once it trusts the new issuer, so an unchanged one, or one with an empty issuer, never is, and the line says so
		update := fmt.Sprintf(`[ -n "$NEW_OIDC" ] && grep -qF -- "$NEW_OIDC" %s && aws iam update-assume-role-policy %s --policy-document file://%s || echo "trust policy not changed:" %s`,
			file, flag, file, shellWord(name))
		// the role's lines are one command for block, so a refused role leaves out all three
		lines = append(lines, strings.Join([]string{
			fmt.Sprintf(`aws iam get-role %s --query Role.AssumeRolePolicyDocument --output json > %s`, flag, file),
			perl, update}, "\n"))
	}
	q.code(lines...)
	// checking if the issuer got the placeholder for a line break or another hidden character, if so the step says where to find it
	if odd {
		q.printf("The source's OIDC issuer has a line break or another character a command\n" +
			"line can't show, so `OLD_OIDC` is `<source-oidc-issuer-host>`. Check it on\n" +
			"the source with `aws eks describe-cluster --query cluster.identity.oidc.issuer`\n" +
			"and put in its host, without `https://`.\n\n")
	}
}

// placeholderIssuer stands in for the source's OIDC issuer host when its unknown or cant go on a command line
const placeholderIssuer = "<source-oidc-issuer-host>"

// roleFlag gives back --role-name and the role as aws's argument, one word, flagArg refuses a role aws could read as something else, its defined in restore_args.go
func roleFlag(name string) string {
	return flagArg("--role-name", name)
}

// trustFile gives back the quoted file a role's trust policy is saved in, ./ first when the role starts with -, so perl never reads the file as a switch, -e would run the rest as code
func trustFile(name string) string {
	f := name + "-trust.json"
	// checking if the file starts with -, if so ./ names the same file
	if strings.HasPrefix(f, "-") {
		f = "./" + f
	}
	return shellWord(f)
}

// podIdentitySteps writes the pod identity associations to create, or without --aws (notRead) the command that lists them on the source
func (d *restoreData) podIdentitySteps(q *playbook, pods []*snapshotv1alpha1.PodIdentityAssociation, notRead bool) {
	// checking if associations were read, otherwise if its EKS and aws wasnt read
	switch {
	case len(pods) > 0:
		q.printf("**EKS Pod Identity.** Associations are EKS settings, not Kubernetes objects;\n" +
			"create them for the new cluster (the roles already trust Pod Identity):\n\n")
		var lines []string
		// building a create command per association
		for _, a := range pods {
			role := flagArg("--role-arn", a.RoleArn)
			// checking if --cloud couldn't describe it, if so its role is the source's to look up, aws eks describe-pod-identity-association shows it
			if a.RoleArn == "" {
				role = "--role-arn '<role ARN, see aws eks describe-pod-identity-association on the source>'"
			}
			// each value from the snapshot is checked by flagArg, aws reads a value starting with file:// as a file, its defined in restore_args.go
			lines = append(lines, fmt.Sprintf(`aws eks create-pod-identity-association --region "$REGION" --cluster-name "$DST_CLUSTER" %s %s %s`,
				flagArg("--namespace", a.Namespace), flagArg("--service-account", a.ServiceAccount), role))
		}
		q.code(lines...)
	case d.eks && notRead:
		q.printf("**EKS Pod Identity.** Associations are EKS settings, not Kubernetes objects.\n" +
			"Export with `--cloud` to have them listed here, or list them on the source\n" +
			"and create each for the new cluster:\n\n")
		q.code(fmt.Sprintf(`aws eks list-pod-identity-associations --region "$REGION" %s`, flagArg("--cluster-name", d.source)))
	}
}

// nonEKSRolesNote lists the service accounts that name IAM roles, which get no AWS credentials off EKS
// the annotation needs EKS's webhook, so theres no command here
func nonEKSRolesNote(p *playbook, roles []irsaRole) {
	p.section("Service accounts with AWS roles")
	p.printf("These service accounts name AWS IAM roles (IRSA), which only EKS acts on.\n" +
		"On EKS, the roles must trust the new cluster's OIDC provider; elsewhere,\n" +
		"give the workloads the new platform's own identity instead (Azure or GKE\n" +
		"Workload Identity, a Secret), or leave the annotation, which only EKS reads:\n\n")
	p.printf("| Service account | Role |\n|---|---|\n")
	// writing a table row per service account
	for _, r := range roles {
		p.printf("| %s | `%s` |\n", textPath(r.ns, r.sa), cell(r.role))
	}
	p.printf("\n")
}

// awsIDsStep lists the aws resources the manifests name, in the aws playbook when there is one
func (d *restoreData) awsIDsStep(p *playbook, ids []awsIDRef) {
	q := d.awsp
	// checking if theres no aws playbook, if so the step goes in RESTORE.md itself
	if q == nil {
		q = p
	}
	q.section("AWS resources the manifests name")
	q.printf("**AWS resources the manifests name.** Check that the new cluster can reach\n" +
		"each (same account and region, security groups, subnets); change the ones\n" +
		"that differ before applying:\n\n")
	q.printf("| ID | Where |\n|---|---|\n")
	// writing a table row per id and place
	for _, id := range ids {
		q.printf("| `%s` | %s |\n", cell(id.id), textCell(id.where))
	}
	q.printf("\n")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
