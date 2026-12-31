// Package finding classes every finding code by what an export does with it, so none stays in the snapshot unseen by default
// an Incomplete finding means the export lacks what the source holds, the cli prints it, README.md lists it and export exits 3
// a Warning is printed and listed, an Elsewhere one has a section of its own, and a Quiet one stays in the snapshot for a stated reason
package finding

import (
	"fmt"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// Class is what an export does with a finding
type Class int

const (
	// Incomplete is a finding that means the export lacks what the source holds, or won't restore as written
	// export prints it, README.md lists it, and export exits 3 unless --allow-incomplete is given
	Incomplete Class = iota + 1
	// Warning is a finding export prints and README.md lists under warnings
	Warning
	// Elsewhere is a finding a section of its own shows, like the cleanup suggestions, Why says which
	Elsewhere
	// Quiet is a finding kept in the snapshot only, Why says why
	Quiet
)

// String gives back the class's name, for test messages
func (c Class) String() string {
	switch c {
	case Incomplete:
		return "Incomplete"
	case Warning:
		return "Warning"
	case Elsewhere:
		return "Elsewhere"
	case Quiet:
		return "Quiet"
	}
	return "unset"
}

// Kind is a code's class, and for Elsewhere where it shows, for Quiet why it isnt shown
type Kind struct {
	Class Class
	Why   string
	// Error is set for a code whose message ends with an error the API server, a webhook or the network gave, which can quote what it was sent
	// its what README.md writes in place of the message, with %s for the part of the message before its first ": ", like the type, see Safe
	Error string
}

// kinds is every finding code SetDrift writes, by class, finding_test.go fails on a code missing here
// a code missing here at run time is a Warning, see Of
var kinds = map[string]Kind{
	// what the read left out, so the export lacks what the source holds
	"DISCOVERY_PARTIAL":           {Class: Incomplete, Error: "discovery couldn't read some API groups, so their types weren't read"},
	"DISCOVERY_BAD_GROUP_VERSION": {Class: Incomplete, Error: "discovery gave an API group version it couldn't read, so its types weren't read"},
	"DISCOVERY_BAD_KIND":          {Class: Incomplete},
	"LIST_FAILED":                 {Class: Incomplete, Error: "%s couldn't be listed"},
	"LIST_DENIED":                 {Class: Incomplete},
	"LIST_NOT_TRIED":              {Class: Incomplete},
	"HYDRATE_FAILED":              {Class: Incomplete, Error: "%s couldn't be read in full"},
	"NAMESPACE_GET_FAILED":        {Class: Incomplete, Error: "%s couldn't be read"},
	"NAMESPACE_SCOPED_ACCESS":     {Class: Incomplete},
	"NAMESPACE_READABLE_ONLY":     {Class: Incomplete},
	"UNBUILDABLE_KEY_SKIPPED":     {Class: Incomplete},

	// shown as warnings
	"SERVER_VERSION_UNKNOWN":       {Class: Warning, Error: "the API server's version couldn't be read"},
	"NAMESPACE_NOT_FOUND":          {Class: Warning},
	"OWNER_GET_FAILED":             {Class: Warning, Error: "%s, an owner of an object, couldn't be read"},
	"LIST_STORAGE_VERSION":         {Class: Warning, Error: "%s was read at the version its CustomResourceDefinition stores, as its preferred version failed"},
	"NOT_MANIFEST_SKIPPED":         {Class: Warning},
	"UNNAMED_SKIPPED":              {Class: Warning},
	"KUSTOMIZE_LEFT_OUT":           {Class: Warning},
	"SCOPE_UNKNOWN":                {Class: Warning},
	"NAMESPACE_CLEARED":            {Class: Warning},
	"SECRETS_NOT_LISTED":           {Class: Warning},
	"DUPLICATE_RESOURCE":           {Class: Warning},
	"PLATFORM_CONFLICT":            {Class: Warning},
	"CONTROLLER_CREATED":           {Class: Warning},
	"OWNER_NOT_EXPORTED":           {Class: Warning},
	"DEFAULT_ACTIVATION_POLICY":    {Class: Warning},
	"MANAGER_NOT_FOUND":            {Class: Warning},
	"AZURE_PROXY_SIDECAR_ON":       {Class: Warning},
	"AZURE_PROXY_SIDECAR_REJECTED": {Class: Warning},
	"PLATFORM_OBJECT_CHANGED":      {Class: Warning},
	"PLATFORM_EDIT_ONLY":           {Class: Warning},
	"PLATFORM_EDIT_RECENT":         {Class: Warning},
	"PLATFORM_EDIT_CONFLICT":       {Class: Warning},
	"PLATFORM_EDIT_UNKNOWN":        {Class: Warning},
	"ARGOCD_TRACKING_ID_MISMATCH":  {Class: Warning},

	// shown by a section of their own
	"PLATFORM":                    {Class: Elsewhere, Why: "the summary's Platform line and README.md"},
	"PLATFORM_EVIDENCE_LIMITED":   {Class: Elsewhere, Why: "the summary's Platform line says the platform wasn't certain enough"},
	"BEING_DELETED":               {Class: Elsewhere, Why: "the summary's count of resources being deleted"},
	"UNREAD_GROUPS":               {Class: Elsewhere, Why: "the agent's snapshot only, the platform shows it in the cluster's Findings with the command to grant the groups"},
	"UNREAD_AGGREGATED_RESOURCE":  {Class: Elsewhere, Why: "the agent's snapshot only, the platform shows it in the cluster's Findings as optional, with the command to opt in"},
	"UNREAD_CRD_NEEDS_OPTIN":      {Class: Elsewhere, Why: "the agent's snapshot only, the platform shows it in the cluster's Findings as an opt-in, with the command to grant the CRD"},
	"RBAC_POLICY_MISSING":         {Class: Elsewhere, Why: "the agent's snapshot only, the platform shows it in the cluster's Findings as an error, with the upgrade that puts the policy back"},
	"ACCESS_POLICY_MISSING":       {Class: Elsewhere, Why: "the agent's snapshot only, the platform shows it in the cluster's Findings, an error when the policies went missing, a warning when the chart turned them off"},
	"RBAC_SYNC_FAILED":            {Class: Elsewhere, Why: "the agent's snapshot only, the platform shows it in the cluster's Findings as an error, with what the role syncer found"},
	"DELETION_STUCK":              {Class: Elsewhere, Why: "the cleanup suggestions"},
	"TERMINATED_PODS_TO_CLEANUP":  {Class: Elsewhere, Why: "the cleanup suggestions"},
	"JOBS_WITHOUT_TTL":            {Class: Elsewhere, Why: "the cleanup suggestions"},
	"JOB_TTL_LONG":                {Class: Elsewhere, Why: "the cleanup suggestions"},
	"CRONJOB_HISTORY_LIMIT":       {Class: Elsewhere, Why: "the cleanup suggestions"},
	"DEPLOYMENT_HISTORY_LIMIT":    {Class: Elsewhere, Why: "the cleanup suggestions"},
	"HOOKS_SKIPPED":               {Class: Elsewhere, Why: "README.md's hooks left out"},
	"FINISHED_JOBS_NOT_WRITTEN":   {Class: Elsewhere, Why: "RESTORE.md's jobs that ran once"},
	"RAN_ONCE":                    {Class: Elsewhere, Why: "RESTORE.md's jobs that ran once"},
	"RUN_ONCE_EXPORTED":           {Class: Elsewhere, Why: "RESTORE.md's what runs again once applied"},
	"BARE_POD":                    {Class: Elsewhere, Why: "RESTORE.md's what runs again once applied"},
	"SECRET_IN_MANIFEST":          {Class: Elsewhere, Why: "the summary's held back resources and README.md"},
	"VALUE_NOT_CHECKED":           {Class: Elsewhere, Why: "the summary's held back resources and README.md, as SECRET_IN_MANIFEST"},
	"SECRET_FILLED_BY_CONTROLLER": {Class: Elsewhere, Why: "RESTORE.md's secrets step"},
	"AWS_AUTH_NODE_ROLES_DROPPED": {Class: Elsewhere, Why: "the summary's node role mappings and RESTORE.md's apply step"},
	"AWS_AUTH_ROLES_UNREAD":       {Class: Elsewhere, Why: "the summary's aws-auth line and RESTORE.md's apply step"},
	"STORAGE_CLASS_KEPT":          {Class: Elsewhere, Why: "RESTORE.md's storage classes"},
	"STORAGE_CLASS_DROPPED":       {Class: Elsewhere, Why: "RESTORE.md's storage classes"},

	// kept in the snapshot only
	"READ_LIMITED":                 {Class: Quiet, Why: "the capture's own settings left these out, as whoever set them asked"},
	"METRICS_API_UNAVAILABLE":      {Class: Quiet, Why: "only the metrics APIs failed discovery, they hold live metrics, which no export writes"},
	"RUNTIME_STATE_SKIPPED":        {Class: Quiet, Why: "runtime state like Events and Leases is left out by design, the cluster makes its own"},
	"NAMESPACE_DEFAULTED":          {Class: Quiet, Why: "the object goes where kubectl apply puts it without -n, so nothing changes"},
	"TERMINATED_PODS_SKIPPED":      {Class: Quiet, Why: "a finished Pod's controller or its owner makes it again, the cleanup suggestions count them"},
	"DELETING_SKIPPED":             {Class: Quiet, Why: "the cluster is removing it, so a new cluster shouldn't get it"},
	"HOOK_RESOURCE":                {Class: Quiet, Why: "the hook's chart or app makes it on each sync, README.md's hooks say so"},
	"GENERATED_SKIPPED":            {Class: Quiet, Why: "a controller makes these from an object the export keeps"},
	"OWNER_DELETED_SKIPPED":        {Class: Quiet, Why: "their owner is gone, so garbage collection deletes them"},
	"HELM_RELEASE_RECORDS_SKIPPED": {Class: Quiet, Why: "Helm writes its own release records on install, RESTORE.md's helm step installs the releases"},
	"REPLICAS_FROM_HPA":            {Class: Quiet, Why: "the HorizontalPodAutoscaler sets replicas on the new cluster"},
	"NODE_PORT_DROPPED":            {Class: Quiet, Why: "the new cluster picks its own nodePort, as it does for any Service"},
	"EKS_IDENTITY_REMOVED":         {Class: Quiet, Why: "an injected value the EKS webhook adds back on the new cluster"},
	"AZURE_IDENTITY_REMOVED":       {Class: Quiet, Why: "an injected value the Azure webhook adds back on the new cluster"},
	"ISTIO_SIDECAR_REMOVED":        {Class: Quiet, Why: "an injected sidecar Istio adds back on the new cluster"},
	"LINKERD_PROXY_REMOVED":        {Class: Quiet, Why: "an injected proxy Linkerd adds back on the new cluster"},
	"DAPR_SIDECAR_REMOVED":         {Class: Quiet, Why: "an injected sidecar Dapr adds back on the new cluster"},
	"VAULT_AGENT_REMOVED":          {Class: Quiet, Why: "an injected agent Vault adds back on the new cluster"},
	"DATADOG_INJECTION_REMOVED":    {Class: Quiet, Why: "an injected value Datadog adds back on the new cluster"},
	"OTEL_SIDECAR_REMOVED":         {Class: Quiet, Why: "an injected sidecar the OpenTelemetry Operator adds back on the new cluster"},
	"OTEL_INSTRUMENTATION_REMOVED": {Class: Quiet, Why: "injected instrumentation the OpenTelemetry Operator adds back on the new cluster"},
}

// Of takes a finding code and gives back its kind, a code with none is a Warning, so its shown
func Of(code string) Kind {
	// checking if the code has a class, if not its shown as a warning
	if k, ok := kinds[code]; ok {
		return k
	}
	return Kind{Class: Warning}
}

// Safe takes a finding's code and message and gives back what README.md writes for it, the message itself unless its code ends it with an error
// for one that does, its the code's Error with the part before the first ": " in it, and the error's class, so no error text a cluster gave, which can quote an object, reaches Git
// the class is read from the error alone, never from that part, so a type named like webhooks.acme.io never reads as a webhook's failure
func Safe(code, msg string) string {
	k := Of(code)
	// checking if the message ends with an error, if not its written as it is
	if k.Error == "" {
		return msg
	}
	line, errPart := k.Error, msg
	// checking if the wording names what failed, if so its the part of the message before the error, and the error is what follows it
	if strings.Contains(line, "%s") {
		subject, rest, _ := strings.Cut(msg, ": ")
		line = fmt.Sprintf(line, subject)
		errPart = rest
	}
	// invoking Reason for the class of the error, its defined below
	return line + " (" + Reason(errPart) + ")"
}

// Reason takes an error's text, without what failed before it, and gives back its class, the words README.md writes in place of the text
// a message SetDrift stored, by redact.ErrorText, has a part that starts with its class, its defined in pkg/redact/errtext.go
// an older snapshot's message, with the error's own text, is read by its words, a webhook first, as its error can carry a refusal or a timeout of its own
func Reason(errText string) string {
	// going through the parts of the text, after each ": " or "; ", for one that starts with a class
	for _, seg := range strings.Split(strings.ReplaceAll(errText, "; ", ": "), ": ") {
		// checking each class, the part is it alone or it before its structure in parentheses
		for _, c := range redact.ErrorClasses {
			if seg == c || strings.HasPrefix(seg, c+" (") {
				return c
			}
		}
	}
	m := strings.ToLower(errText)
	// checking the error's words, as an older snapshot kept them
	switch {
	case strings.Contains(m, "webhook"):
		return "webhook failed"
	case strings.Contains(m, "forbidden"), strings.Contains(m, "unauthorized"):
		return "forbidden"
	case strings.Contains(m, "timeout"), strings.Contains(m, "timed out"), strings.Contains(m, "deadline exceeded"):
		return "timeout"
	}
	return "other"
}

// Codes takes a class and gives back every code of it, sorted, for the tests that check each is shown
func Codes(c Class) []string {
	var out []string
	// going through every code, keeping those of the class
	for code, k := range kinds {
		if k.Class == c {
			out = append(out, code)
		}
	}
	slices.Sort(out)
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
