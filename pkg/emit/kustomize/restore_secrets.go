// writes RESTORE.md's secrets step, the values to supply, how to supply them, and what a controller writes again on its own

package kustomize

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	yamlv3 "go.yaml.in/yaml/v3"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// secrets writes the step for the secret values to supply, by file and line, and the ones a controller writes again
func (d *restoreData) secrets(p *playbook) {
	var redacted, generated, tokenFiles []writtenFile
	var tokens []string
	// sorting the written files into redacted ones, controller-generated ones and service account tokens
	for _, w := range d.written {
		// checking if its a service account token Secret, if so its listed, str and of are defined in manifest.go
		token := w.resource.Kind == "Secret" && w.resource.ApiVersion == "v1" && str(d.manifests.of(w.resource), "type") == "kubernetes.io/service-account-token"
		if token {
			tokens = append(tokens, w.resource.Namespace+"/"+w.resource.Name)
		}
		// checking if a reference-only file needs values from the user, or only holds what a controller generated
		// NeedsValues and Generated are defined in kustomize.go, hasFinding in restore.go
		switch {
		case !w.referenceOnly:
		case token:
			// a token Secret is never copied from the source, its token wont work in the new cluster, so a value to fill, like an annotation, is filled in its file
			if NeedsValues(w.resource) {
				tokenFiles = append(tokenFiles, w)
			}
		case hasFinding(w.resource, redact.SecretFilledByController):
			// a Secret its controller fills in is created empty, as the finding says, and a value a person wrote, like an annotation, is supplied after
			generated = append(generated, w)
			if NeedsValues(w.resource) {
				redacted = append(redacted, w)
			}
		case NeedsValues(w.resource):
			redacted = append(redacted, w)
		case len(Generated(w.resource)) > 0:
			generated = append(generated, w)
		}
	}
	// invoking unlisted for the note on Secrets the cluster refused, its defined below
	note := d.unlisted()
	// checking if there are none of the three and no note, if so theres no step
	if len(redacted)+len(generated)+len(tokens) == 0 && note == "" {
		return
	}
	p.section("Secrets")
	// checking if the cluster refused Secrets, if so unlistedSteps lists the ones to make again, its defined below
	if note != "" {
		d.unlistedSteps(p, note)
	}
	// a tool created some of them empty and the controller only fills them in, so they must exist first
	var fill, nothing []writtenFile
	// splitting the generated ones into those to create empty and those their controller creates and writes on its own
	for _, w := range generated {
		// invoking hasFinding and checking if the controller only fills the Secret in, its defined in restore.go, redact.SecretFilledByController in pkg/redact/redact.go
		if hasFinding(w.resource, redact.SecretFilledByController) {
			fill = append(fill, w)
		} else {
			nothing = append(nothing, w)
		}
	}
	// checking if some must be created empty, if so createEmptySteps writes how, its defined below
	if len(fill) > 0 {
		createEmptySteps(p, fill, redacted)
	}
	// checking if some are created and written by their controller alone, if so nothingToDo lists them, its defined below
	if len(nothing) > 0 {
		nothingToDo(p, nothing)
	}
	// checking if some values must be supplied, if so redactedSteps writes the ways to do it, its defined below
	if len(redacted) > 0 {
		d.redactedSteps(p, redacted)
	}
	// checking if there are service account tokens, if so the step says they get new values
	if len(tokens) > 0 {
		p.printf("Service account tokens (%s) are created again with new values, and\n"+
			"tokens copied out of the source cluster stop working in the new one.\n",
			codeList(tokens))
	}
	// checking if a token Secret holds another redacted value, if so its filled in its file and applied, tokenFillSteps is defined below
	if len(tokenFiles) > 0 {
		tokenFillSteps(p, tokenFiles)
	}
}

// unlisted gives back the note on Secrets the read didnt list, empty when it has no SECRETS_NOT_LISTED finding, collect.SecretsNotListed
// the note says where from the scope, as the table below it does, so the two never disagree, a read can have more than one such finding, like one per namespace list and one for the fetch in full
// the why in parentheses at the end of the findings goes after, when every finding gives the same one
func (d *restoreData) unlisted() string {
	var whys []string
	// going through the snapshot's findings for the ones the read adds, collect.SecretsNotListed, keeping each one's why
	for _, f := range d.s.GetFindings() {
		if f.GetCode() != "SECRETS_NOT_LISTED" {
			continue
		}
		why := ""
		if i := strings.Index(f.GetMessage(), " ("); i >= 0 && strings.HasSuffix(f.GetMessage(), ")") {
			why = f.GetMessage()[i:]
		}
		if !slices.Contains(whys, why) {
			whys = append(whys, why)
		}
	}
	// checking if the read has none, if so theres no note
	if len(whys) == 0 {
		return ""
	}
	why := ""
	// checking if they all give the same why, if so its kept
	if len(whys) == 1 {
		why = whys[0]
	}
	// invoking unreadSecretNamespaces for where they werent read, its defined below
	all, unread := d.unreadSecretNamespaces()
	if all {
		return "Secrets weren't listed" + why
	}
	// invoking sortedMapKeys for the namespaces in order, its defined in restore.go, and codeList for each as code, its defined below
	return "Secrets weren't listed in " + text.Plural(len(unread), "namespace", "namespaces") + ": " + codeList(sortedMapKeys(unread)) + why
}

// unlistedSteps writes the note on the Secrets the cluster refused, then each Secret the workloads name, to make again with its keys, from the inventory's references
// the references come from a walk of every object, inventory.SecretReferences in pkg/inventory/secretrefs.go, names and keys only, the export read no value
// when only some namespaces refused them, the table holds only the Secrets of those, the others were read and are in the export
func (d *restoreData) unlistedSteps(p *playbook, note string) {
	p.printf("%s.\n", note)
	// invoking unreadSecretNamespaces for where they werent read, its defined below
	all, unread := d.unreadSecretNamespaces()
	var refs []*snapshotv1alpha1.SecretReference
	// keeping the references to Secrets in a namespace that wasnt read
	for _, r := range d.s.GetInventory().GetSecretReferences() {
		if all || unread[r.GetNamespace()] {
			refs = append(refs, r)
		}
	}
	// checking if no object names one, if so theres nothing to list
	if len(refs) == 0 {
		p.printf("\nNo exported object names a Secret%s.\n", text.Choose(all, "", " in those namespaces"))
		return
	}
	p.printf("\nCreate these in the new cluster before the workloads that read them start, all but\n" +
		"those a controller fills in. The table lists only the Secrets the exported objects\n" +
		"name, with the keys they read. The source cluster may hold others nothing here\n" +
		"names, like Argo CD's repository credentials or Secrets an operator reads by\n" +
		"name, so check it for those too:\n\n")
	p.printf("| Secret | Keys | Named by |\n|---|---|---|\n")
	// a row for each Secret, every key when a reference takes them all, like envFrom
	for _, r := range refs {
		// invoking keysCell for the row's keys, its defined below
		cellKeys := keysCell(r)
		name := codeCell(r.GetNamespace() + "/" + r.GetName())
		// checking if the redactor took the name, if so the row says so rather than show the placeholder
		if strings.Contains(r.GetName(), redact.Placeholder) {
			name = "a redacted name in " + codeCell(r.GetNamespace())
		}
		p.printf("| %s | %s | %s |\n", name, cellKeys, cell(comment(strings.Join(r.GetReferencedBy(), ", "))))
	}
}

// keysCell gives back a table row's keys, each a code span safe in a cell, invoking codeCell, its defined below
// a Secret a controller writes says so, with the keys other objects name beyond the ones it writes, as those a person still supplies
// one a controller merges keys into, an ExternalSecret with creationPolicy Merge, says to create it with the keys a person supplies, and which keys the controller merges
func keysCell(r *snapshotv1alpha1.SecretReference) string {
	c, m := r.GetFilledBy(), r.GetMergedBy()
	var keys []string
	// going through the keys named, leaving out the ones the controller writes, all of them when it writes every key
	for _, k := range r.GetKeys() {
		if (c != "" || m != "") && (len(r.GetFilledKeys()) == 0 || slices.Contains(r.GetFilledKeys(), k)) {
			continue
		}
		keys = append(keys, codeCell(k))
	}
	// checking if a controller writes it, if so the row says not to make it, invoking textCell for the controller's name, its defined in manifest.go
	if c != "" {
		// checking if other objects name keys it doesnt write, if so the row lists them to supply
		if len(keys) > 0 {
			return strings.Join(keys, ", ") + "; " + textCell(c) + " fills in the rest"
		}
		return "filled in by " + textCell(c) + "; don't create by hand"
	}
	// checking if a controller merges keys into it, if so the row says to make it with the keys a person supplies, and names the ones merged
	if m != "" {
		merged := "every key it's given"
		// checking if it names the keys it merges, if so theyre listed
		if len(r.GetFilledKeys()) > 0 {
			var fk []string
			for _, k := range r.GetFilledKeys() {
				fk = append(fk, codeCell(k))
			}
			merged = strings.Join(fk, ", ")
			// checking if a reference takes every key, if so the other keys are a person's too
			if r.GetAllKeys() {
				keys = append(keys, "every other key")
			}
		}
		// checking if a person supplies any key, if not its created empty
		if len(keys) == 0 {
			return "create it empty; " + textCell(m) + " merges " + merged
		}
		return "create it with " + strings.Join(keys, ", ") + "; " + textCell(m) + " merges " + merged
	}
	// checking if a reference takes every key, if so the row says so
	if r.GetAllKeys() {
		keys = append(keys, "every key")
	}
	return strings.Join(keys, ", ")
}

// unreadSecretNamespaces gives back where the read left core Secrets unread, all true when its every namespace, otherwise the namespaces, from the snapshot's scope
func (d *restoreData) unreadSecretNamespaces() (bool, map[string]bool) {
	ns := map[string]bool{}
	// going through what the read couldnt read, for core Secrets
	for _, u := range d.s.GetScope().GetUnread() {
		if u.GetGroup() != "" || u.GetKind() != "Secret" {
			continue
		}
		// checking if its every namespace, if so theres no need to look further
		if u.GetNamespace() == "" {
			return true, nil
		}
		ns[u.GetNamespace()] = true
	}
	// checking if the scope says nothing of Secrets, if so the note stands for all of them
	return len(ns) == 0, ns
}

// tokenFillSteps writes the files of service account token Secrets that hold a redacted value besides the token, to fill in and apply, the token controller writes the token
func tokenFillSteps(p *playbook, files []writtenFile) {
	p.printf("\nSome of them also hold redacted values. Fill those in from wherever they\n" +
		"are kept, then apply each file; the token controller writes the token:\n\n")
	// listing each file with the lines to fill in, fillLines is defined below
	for _, w := range files {
		p.printf("- %s (%s %s)\n", inlineCode(w.path), textCell(w.resource.Kind), inlineCode(w.resource.Namespace+"/"+w.resource.Name))
		fillLines(p, w)
	}
	p.printf("\n")
	var apply []string
	// building an apply command per file
	for _, w := range files {
		apply = append(apply, fmt.Sprintf(`kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f %s`, shellWord(w.path)))
	}
	p.code(apply...)
}

// createEmptySteps writes the commands that create, empty, the Secrets a tool creates and only a controller fills in, then restart their namespaces
// a Secret also in redacted holds a value a person wrote, like an annotation, so the step says its supplied after
func createEmptySteps(p *playbook, fill, redacted []writtenFile) {
	// held tells if a Secret also holds a value a person wrote, so its in redacted too
	held := func(w writtenFile) bool {
		return slices.ContainsFunc(redacted, func(x writtenFile) bool { return x.resource == w.resource })
	}
	some := slices.ContainsFunc(fill, held)
	p.printf("**Create these empty.** Only their controller wrote their values, and it\n" +
		"writes them again in the new cluster, but it does not create the Secret:\n" +
		"the installation did, empty. Until it exists the controller fails to\n")
	// checking if one also holds a value a person wrote, if so the step says its left out here and supplied below
	if some {
		p.printf("start. Apply them, then restart the namespace. A value a person wrote, like\n" +
			"an annotation, is left out here and supplied below, never the placeholder:\n\n")
	} else {
		p.printf("start. The files have no values; apply them, then restart the namespace:\n\n")
	}
	var lines, nss []string
	// building an apply command per file, controllersOf is defined below, comment in internal/shellmd
	for _, w := range fill {
		// checking if it also holds a value a person wrote, if so its created from the file without those fields, by kubectl and jq, so the placeholder is never applied
		if held(w) {
			paths := heldPaths(w.resource)
			// checking if no field to leave out was found, if so its not created here, the ways below create it with its values
			if len(paths) == 0 {
				continue
			}
			lines = append(lines, fmt.Sprintf(`kubectl --context "$DST" create --dry-run=client -o json -f %s | jq %s | kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f -   # filled in by %s`,
				shellWord(w.path), shellWord("del("+strings.Join(paths, ", ")+")"), comment(controllersOf(w.resource))))
		} else {
			lines = append(lines, fmt.Sprintf(`kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f %s   # filled in by %s`,
				shellWord(w.path), comment(controllersOf(w.resource))))
		}
		// checking if the namespace isnt listed yet, and isnt restarted after the values are supplied below, if so its added
		if !slices.Contains(nss, w.resource.Namespace) && !slices.ContainsFunc(redacted, func(x writtenFile) bool { return x.resource.Namespace == w.resource.Namespace }) {
			nss = append(nss, w.resource.Namespace)
		}
	}
	sort.Strings(nss)
	// building a restart command per namespace, shellWord is defined in internal/shellmd
	for _, ns := range nss {
		lines = append(lines, fmt.Sprintf(`kubectl --context "$DST" -n %s rollout restart deployment,statefulset`, argWord(ns)))
	}
	p.code(lines...)
	// checking if a namespace is restarted only below, if so the step says so
	if some {
		p.printf("A namespace with a value to supply is restarted once, after it's supplied.\n\n")
	}
}

// heldPaths gives back the jq paths of r's values someone must supply, its annotations, data and stringData keys, for the create-empty apply to leave out
func heldPaths(r *snapshotv1alpha1.Resource) []string {
	var out []string
	// going through r's redactions for the values to supply
	for _, red := range r.GetRedactions() {
		// invoking needsValue and checking if the redaction left no value to fill in, if so its skipped, its defined in kustomize.go
		if !needsValue(red) {
			continue
		}
		// checking which field the value is in, an annotation or a data key, jqString is defined below
		if k, ok := strings.CutPrefix(red.GetPath(), "metadata.annotations."); ok {
			out = append(out, ".metadata.annotations["+jqString(k)+"]")
		} else if field, k, ok := strings.Cut(red.GetPath(), "."); ok && (field == "data" || field == "stringData") {
			out = append(out, "."+field+"["+jqString(k)+"]")
		}
	}
	return out
}

// nothingToDo lists the Secrets whose controller writes them again, so restoring them would only fight it
func nothingToDo(p *playbook, nothing []writtenFile) {
	p.printf("**No action needed** for these: only their controller wrote their values (a\n" +
		"generated password or key, a certificate it issues), and it creates and\n" +
		"writes them again in the new cluster. Restoring the old values would fight it.\n\n")
	// listing each one with the controller that writes it
	for _, w := range nothing {
		// the name comes from the snapshot, so its a code span, inlineCode is defined in internal/shellmd
		p.printf("- %s %s, by %s\n", textCell(w.resource.Kind), inlineCode(w.resource.Namespace+"/"+w.resource.Name), codeList(controllerNames(w.resource)))
	}
	p.printf("\n")
}

// redactedSteps writes the ways to supply the redacted values, then the restarts that make workloads read them
func (d *restoreData) redactedSteps(p *playbook, redacted []writtenFile) {
	p.printf("These files hold `%s` instead of secret values and were not applied with\n"+
		"the rest; Pods that use them wait until they exist. Supply the values one\n"+
		"of these ways. In a Secret marked *merge*, a controller writes the other\n"+
		"keys: only the keys listed are restored, and the controller's are left to\n"+
		"it.\n\n", "SETDRIFT_REDACTED")
	// the ways are lettered in order, the secret manager first, then filling in the files, and copying from the source last, as it moves the values through the shell
	letter := 'A'
	next := func() string { l := string(letter); letter++; return l }
	// checking if secrets went to an external store, if so externalSecretsSteps writes that way first, its defined below
	if len(d.remotes) > 0 {
		d.externalSecretsSteps(p, next())
	}
	// invoking fillInFiles and copyFromSource for the other ways, theyre defined below
	fillInFiles(p, redacted, next())
	copyFromSource(p, redacted, d.moved, next())
	// invoking restartSteps so workloads read the restored values, its defined below
	restartSteps(p, redacted)
	// invoking pullSecretNote about the registry, wherever the cluster runs, since ECR tokens expire, its defined below
	pullSecretNote(p, redacted)
	// invoking countNonSecrets and checking if objects other than Secrets hold secret values, if so the step suggests moving them into Secrets, its defined below
	if n := countNonSecrets(redacted); n > 0 {
		p.printf("%s other than Secrets hold secret values (see the files above). Moving\n"+
			"those values into Secrets and referencing them makes the next export apply\n"+
			"without this step.\n\n", text.Plural(n, "object", "objects"))
	}
}

// copyFromSource writes the way under letter, copying the values from the source cluster straight to the new one, never to disk
// its for a migration only, as it needs the source cluster alive and moves every value through the shell that runs it
// a Secret the export made from a workload's values isnt in the source cluster, so its built from the workload there, still never written to disk
func copyFromSource(p *playbook, redacted []writtenFile, moved map[*snapshotv1alpha1.Resource]*movedSecret, letter string) {
	p.printf("**%s. Copy them from the source cluster** (migration only, moves values\n"+
		"through your shell). It needs the source cluster still running. You run\n"+
		"these commands, and each value goes from the source cluster through your\n"+
		"shell to the new one, never to disk:\n\n", letter)
	var lines []string
	// building a copy command per file
	for _, w := range redacted {
		r := w.resource
		// checking if the export made this Secret from a workload's values, if so invoking fromWorkload to build it from the workload, its defined below
		if ms := moved[r]; ms != nil {
			lines = append(lines, fromWorkload(r, ms))
			continue
		}
		// checking if a controller writes some of its keys, if so only the keys a person wrote are copied, under their own field manager
		if len(Generated(r)) > 0 {
			var keys, anns []string
			// collecting the keys and annotations that were redacted as secret values
			for _, red := range r.Redactions {
				// checking if the redaction is a secret value, if so its key may be copied
				if red.Reason == snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE {
					field, key, _ := strings.Cut(red.Path, ".")
					// checking if its a data or stringData key, the live object holds both under data, jqString is defined below
					if field == "data" || field == "stringData" {
						k := jqString(key)
						keys = append(keys, k+": .data["+k+"]")
					}
					// checking if its an annotation, if so its copied too
					if ann, ok := strings.CutPrefix(red.Path, "metadata.annotations."); ok {
						k := jqString(ann)
						anns = append(anns, k+": .metadata.annotations["+k+"]")
					}
				}
			}
			meta := "name: .metadata.name, namespace: .metadata.namespace"
			// checking if the Secret was created empty from its file under the same field manager, if so all of that metadata is copied, so the apply doesnt drop what the file set
			if hasFinding(r, redact.SecretFilledByController) {
				meta += `, labels: (.metadata.labels // {}), annotations: ((.metadata.annotations // {}) | del(.["kubectl.kubernetes.io/last-applied-configuration"]))`
			} else if len(anns) > 0 {
				meta += ", annotations: {" + strings.Join(anns, ", ") + "}"
			}
			program := `{apiVersion: "v1", kind: "Secret", metadata: {` + meta + `}`
			// checking if a data key is copied, if so theres a data map, an empty one would claim nothing
			if len(keys) > 0 {
				program += `, data: {` + strings.Join(keys, ", ") + `}`
			}
			program += `}`
			lines = append(lines, fmt.Sprintf(`kubectl --context "$SRC" -n %s get %s -o json | jq %s | kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f -   # merge`,
				argWord(r.Namespace), kubeObject("secret", r.Name), shellWord(program)))
			continue
		}
		// all of the object is copied, without the fields the source cluster set, KindDir is defined in kustomize.go
		lines = append(lines, fmt.Sprintf(`kubectl --context "$SRC" -n %s get %s -o json | jq 'del(.metadata.uid, .metadata.resourceVersion, .metadata.creationTimestamp, .metadata.managedFields, .metadata.ownerReferences, .metadata.annotations["kubectl.kubernetes.io/last-applied-configuration"], .status)' | kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f -`,
			argWord(r.Namespace), kubeObject(strings.ToLower(KindDir(r.ApiVersion, r.Kind)), r.Name)))
	}
	p.code(lines...)
}

// fromWorkload gives the command that builds a Secret the export made from a workload's values, reading each from the workload in the source cluster
func fromWorkload(r *snapshotv1alpha1.Resource, ms *movedSecret) string {
	var keys []string
	// building each key from where its value is in the workload
	for _, k := range ms.keys {
		keys = append(keys, jqString(k.key)+": ("+k.source+")")
	}
	program := `{apiVersion: "v1", kind: "Secret", type: "Opaque", metadata: {name: ` + jqString(r.Name) + `, namespace: .metadata.namespace}, stringData: {` + strings.Join(keys, ", ") + `}}`
	from := ms.from
	return fmt.Sprintf(`kubectl --context "$SRC" -n %s get %s -o json | jq %s | kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f -   # from %s`,
		argWord(from.Namespace), kubeObject(strings.ToLower(KindDir(from.ApiVersion, from.Kind)), from.Name), shellWord(program), comment(from.Kind+" "+from.Name))
}

// fillInFiles writes the way under letter, the files and lines to fill in, and the applies
func fillInFiles(p *playbook, redacted []writtenFile, letter string) {
	p.printf("**%s. Fill in the files** from wherever the values are kept, then apply each\n"+
		"file. Values under `data:` are base64 (`printf %%s 'value' | base64`). Keys\n"+
		"a controller writes are not in the files.\n\n", letter)
	// checking if an object other than a Secret holds a value to supply, if so the step says its hidden whole, invoking countNonSecrets, its defined below
	if countNonSecrets(redacted) > 0 {
		p.printf("A value outside a Secret, like a config file in a ConfigMap, is hidden whole\n" +
			"when anything in it is secret. Supply the whole value under the key listed.\n\n")
	}
	// listing each file with the lines to fill in
	for _, w := range redacted {
		r := w.resource
		merge := ""
		// checking if a controller writes the other keys, if so the file is marked merge
		if len(Generated(r)) > 0 {
			// the controllers' names come from the snapshot, so each is a code span, codeList is defined below
			merge = ", merge: " + codeList(controllerNames(r)) + " writes the other keys"
		}
		p.printf("- %s (%s %s%s)\n", inlineCode(w.path), textCell(r.Kind), inlineCode(r.Namespace+"/"+r.Name), merge)
		// invoking fillLines to list the lines to fill in, its defined below
		fillLines(p, w)
	}
	p.printf("\n")
	var apply []string
	// building an apply command per file
	for _, w := range redacted {
		apply = append(apply, fmt.Sprintf(`kubectl --context "$DST" apply --server-side --field-manager=setdrift-restore -f %s`, shellWord(w.path)))
	}
	p.code(apply...)
}

// externalSecretsSteps writes the way under letter, External Secrets Operator, and for a new cluster on aws the remote secrets to create there
func (d *restoreData) externalSecretsSteps(p *playbook, letter string) {
	p.printf("**%s. External Secrets Operator.** external-secrets/ has an ExternalSecret\n"+
		"for each Secret (see its README); those marked *merge* add their keys to\n"+
		"the Secret the controller creates (`creationPolicy: Merge`). Put the values\n"+
		"in your secret manager (the remote secrets the README lists, with their\n"+
		"keys; SetDrift never copies them for you), install the operator and its\n"+
		"store, then apply the directory:\n\n", letter)
	p.code(`kubectl --context "$DST" apply -k external-secrets/`)
	// checking if theres an aws playbook and the store is an aws service, if so awsRemoteSecrets writes the commands that create the remote secrets, its defined below
	if q := d.awsp; q != nil && (d.secretService == serviceSecretsManager || d.secretService == serviceParameterStore) {
		d.awsRemoteSecrets(q)
	}
}

// awsRemoteSecrets writes the aws playbook's step that creates the remote secrets in Secrets Manager or Parameter Store, with placeholders for the values
func (d *restoreData) awsRemoteSecrets(q *playbook) {
	// invoking text.Choose to name the service in the heading, its defined in internal/text/text.go
	q.section("Secrets in " + text.Choose(d.secretService == serviceParameterStore, "Parameter Store", "Secrets Manager"))
	q.printf("Before applying external-secrets/ (RESTORE.md's secrets step), create each\n" +
		"remote secret with its values, as JSON with one property per key. Fill in\n" +
		"each `<value>` yourself: SetDrift never copies secret values.\n\n")
	var lines []string
	// building a create command per remote secret
	for _, r := range d.remotes {
		props := make([]string, len(r.properties))
		// a placeholder for each property
		for i, k := range r.properties {
			props[i] = fmt.Sprintf(`%q:"<value>"`, k)
		}
		value := shellWord("{" + strings.Join(props, ",") + "}")
		// checking which service holds it, Parameter Store or Secrets Manager
		if d.secretService == serviceParameterStore {
			lines = append(lines, fmt.Sprintf(`aws ssm put-parameter --region "$REGION" --type SecureString %s --value %s   # replaces %s`,
				flagArg("--name", r.key), value, comment(r.secret)))
		} else {
			lines = append(lines, fmt.Sprintf(`aws secretsmanager create-secret --region "$REGION" %s --secret-string %s   # replaces %s`,
				flagArg("--name", r.key), value, comment(r.secret)))
		}
	}
	q.code(lines...)
}

// restartSteps writes the restarts of the namespaces whose values were restored, since workloads read them when they start
func restartSteps(p *playbook, redacted []writtenFile) {
	var nss []string
	// collecting each namespace once
	for _, w := range redacted {
		// checking if the namespace isnt listed yet, if so its added
		if !slices.Contains(nss, w.resource.Namespace) {
			nss = append(nss, w.resource.Namespace)
		}
	}
	sort.Strings(nss)
	p.printf("Workloads read these values when they start. Restart the workloads in\n" +
		"these namespaces so every component uses the restored values:\n\n")
	var restart []string
	// building a restart command per namespace
	for _, ns := range nss {
		restart = append(restart, fmt.Sprintf(`kubectl --context "$DST" -n %s rollout restart deployment,statefulset,daemonset`, argWord(ns)))
	}
	p.code(restart...)
}

// fillLines lists the lines of a file to fill in, one per redacted value someone must supply
func fillLines(p *playbook, w writtenFile) {
	// one Labeler for the file, so two secret-looking keys in it dont look the same, its defined in pkg/redact/label.go
	var labels redact.Labeler
	// going through the redactions for the secret values
	for _, red := range w.resource.Redactions {
		// invoking needsValue and checking if the redaction left no value to fill in, if so its skipped, its defined in kustomize.go
		if !needsValue(red) {
			continue
		}
		// invoking Path to show the path without a key that looks like a secret, lineOf finds the line by the path as written
		shown := labels.Path(red.Path)
		// invoking lineOf and checking if the field's line was found, if not only its path is listed, its defined below
		if line := lineOf(w.yaml, red.Path); line > 0 {
			p.printf("  - line %d: %s\n", line, inlineCode(shown))
		} else {
			p.printf("  - %s\n", inlineCode(shown))
		}
	}
}

// lineOf gives back the line in doc of the field at path, a redaction path like data.password or spec.template.spec.containers[web].env[TOKEN].value, or 0 if its not found
func lineOf(doc []byte, path string) int {
	var root yamlv3.Node
	// checking if the yaml doesnt parse or is empty, if so theres no line to give
	if err := yamlv3.Unmarshal(doc, &root); err != nil || len(root.Content) == 0 {
		return 0
	}
	// invoking find from the document's top node, its defined below
	return find(root.Content[0], strings.TrimPrefix(path, "."))
}

// find resolves path from node and gives back the line it ends on, or 0
// map keys may contain dots (tls.crt, .dockerconfigjson), so each key is matched against the start of path rather than splitting it
func find(node *yamlv3.Node, path string) int {
	// checking if the node is a map or a list
	switch node.Kind {
	case yamlv3.MappingNode:
		best, line := -1, 0
		// going through the map's key and value pairs
		for i := 0; i+1 < len(node.Content); i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			// checking if the key is all of the path, or the start of it
			switch {
			case path == k.Value:
				return k.Line
			case strings.HasPrefix(path, k.Value+"."), strings.HasPrefix(path, k.Value+"["):
				// checking if this key is longer than the best so far, the longest key wins, "a.b" over "a" for "a.b.c"
				if len(k.Value) > best {
					rest := strings.TrimPrefix(path[len(k.Value):], ".")
					// invoking find on the value for the rest of the path and checking if it was found there
					if l := find(v, rest); l > 0 {
						best, line = len(k.Value), l
					}
				}
			}
		}
		return line
	case yamlv3.SequenceNode:
		// checking if the path doesnt start with a list label, if so it cant go on into a list
		if !strings.HasPrefix(path, "[") {
			return 0
		}
		end := strings.Index(path, "]")
		// checking if the label isnt closed, if so the path cant be followed
		if end < 0 {
			return 0
		}
		label, rest := path[1:end], strings.TrimPrefix(path[end+1:], ".")
		// looking for the item the label names, by its name field or its index
		for i, item := range node.Content {
			// invoking itemName and checking if the item matches the label, its defined below
			if itemName(item) == label || strconv.Itoa(i) == label {
				// checking if the path ends at the item, if so its line is the answer
				if rest == "" {
					return item.Line
				}
				return find(item, rest)
			}
		}
	}
	return 0
}

// itemName gives back a list item's name field, or "", the label redaction paths use for list items
func itemName(n *yamlv3.Node) string {
	// checking if the item isnt a map, if so it has no name field
	if n.Kind != yamlv3.MappingNode {
		return ""
	}
	// looking through the keys for name
	for i := 0; i+1 < len(n.Content); i += 2 {
		// checking if this key is name, if so its value is the item's name
		if n.Content[i].Value == "name" {
			return n.Content[i+1].Value
		}
	}
	return ""
}

// controllersOf names the field managers that wrote r's generated values, sorted and each once
func controllersOf(r *snapshotv1alpha1.Resource) string {
	// invoking controllerNames for the names, its defined below
	return strings.Join(controllerNames(r), ", ")
}

// controllerNames gives back the field managers that wrote r's generated values, sorted and each once
func controllerNames(r *snapshotv1alpha1.Resource) []string {
	var names []string
	// going through each generated value, Generated is defined in kustomize.go
	for _, red := range Generated(r) {
		// a redaction can name several controllers, comma separated
		for _, c := range strings.Split(red.Controller, ",") {
			// checking if the name isnt empty or listed yet, if so its added
			if c != "" && !slices.Contains(names, c) {
				names = append(names, c)
			}
		}
	}
	sort.Strings(names)
	return names
}

// codeList gives back the names as code spans, comma separated, so a name from the snapshot reads as text, inlineCode is defined in internal/shellmd
func codeList(names []string) string {
	spans := make([]string, len(names))
	// making each name a code span
	for i, n := range names {
		spans[i] = inlineCode(n)
	}
	return strings.Join(spans, ", ")
}

// codeCell gives back s as a code span for a markdown table cell, empty when s is
// cell leaves no backtick or "|" in, and comment no control character, theyre defined in manifest.go
func codeCell(s string) string {
	// checking if theres nothing to show, if so theres no span
	if s == "" {
		return ""
	}
	return "`" + cell(comment(s)) + "`"
}

// pullSecret tells if r is an image pull Secret, by its type
// the placeholder keeps none of the value, so which registry its for isnt known
func pullSecret(r *snapshotv1alpha1.Resource) bool {
	// checking if its not a core Secret, if so its not a pull Secret
	if r.Kind != "Secret" || r.ApiVersion != "v1" {
		return false
	}
	var m struct {
		Type string `json:"type"`
	}
	// checking if the manifest doesnt parse, if so its not counted as a pull Secret
	if json.Unmarshal([]byte(r.ManifestJson), &m) != nil {
		return false
	}
	return m.Type == "kubernetes.io/dockerconfigjson" || m.Type == "kubernetes.io/dockercfg"
}

// pullSecretNote warns that a pull Secret's registry token may expire
// an Amazon ECR token lasts 12 hours, so a copied or stored value stops working soon after the restore unless whatever refreshed it in the source cluster comes along
func pullSecretNote(p *playbook, redacted []writtenFile) {
	var names []string
	// collecting the pull Secrets, pullSecret is defined above
	for _, w := range redacted {
		// checking if its an image pull Secret, if so its named in the note
		if pullSecret(w.resource) {
			names = append(names, w.resource.Namespace+"/"+w.resource.Name)
		}
	}
	// checking if there are none, if so theres no note
	if len(names) == 0 {
		return
	}
	p.printf("**Registry tokens can expire.** %s %s registry credentials. If they are\n"+
		"for Amazon ECR, the token lasts 12 hours: a copied, filled-in or stored value\n"+
		"stops working within a day. Restore what refreshes it in the source cluster\n"+
		"(often a CronJob, or a controller that rewrites the Secret), or drop the\n"+
		"Secret and let nodes pull with their IAM role: on EKS, a node role with ECR\n"+
		"read access (AmazonEC2ContainerRegistryReadOnly) pulls from its own account,\n"+
		"and from other accounts whose repository policy allows it.\n\n",
		strings.Join(names, ", "), text.Choose(len(names) == 1, "holds", "hold"))
}

// jqString writes s as a jq (json) string literal, so any key is safe in the jq program
func jqString(s string) string {
	b, _ := json.Marshal(s) // a string always marshals
	return string(b)
}

// countNonSecrets counts the files that arent core Secrets
func countNonSecrets(ws []writtenFile) int {
	n := 0
	// going through the files
	for _, w := range ws {
		// checking if its anything but a v1 Secret, if so its counted
		if !(w.resource.Kind == "Secret" && w.resource.ApiVersion == "v1") {
			n++
		}
	}
	return n
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
