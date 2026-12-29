// Package finding classes every finding code by what an export does with it, so none stays in the snapshot unseen by default
// an Incomplete finding means the export lacks what the source holds, the cli prints it, README.md lists it and export exits 3
// a Warning is printed and listed, an Elsewhere one has a section of its own, and a Quiet one stays in the snapshot for a stated reason
package finding

import "slices"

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
}

// kinds is every finding code SetDrift writes, by class, finding_test.go fails on a code missing here
// a code missing here at run time is a Warning, see Of
var kinds = map[string]Kind{
	// what the read left out, so the export lacks what the source holds
	"DISCOVERY_PARTIAL":           {Class: Incomplete},
	"DISCOVERY_BAD_GROUP_VERSION": {Class: Incomplete},
	"DISCOVERY_BAD_KIND":          {Class: Incomplete},
	"LIST_FAILED":                 {Class: Incomplete},
	"LIST_DENIED":                 {Class: Incomplete},
	"HYDRATE_FAILED":              {Class: Incomplete},
	"NAMESPACE_GET_FAILED":        {Class: Incomplete},
	"NAMESPACE_SCOPED_ACCESS":     {Class: Incomplete},
	"NAMESPACE_READABLE_ONLY":     {Class: Incomplete},
	"UNBUILDABLE_KEY_SKIPPED":     {Class: Incomplete},

	// shown as warnings
	"SERVER_VERSION_UNKNOWN":       {Class: Warning},
	"NAMESPACE_NOT_FOUND":          {Class: Warning},
	"OWNER_GET_FAILED":             {Class: Warning},
	"LIST_STORAGE_VERSION":         {Class: Warning},
	"NOT_MANIFEST_SKIPPED":         {Class: Warning},
	"UNNAMED_SKIPPED":              {Class: Warning},
	"KUSTOMIZE_LEFT_OUT":           {Class: Warning},
	"SCOPE_UNKNOWN":                {Class: Warning},
	"NAMESPACE_CLEARED":            {Class: Warning},
	"DUPLICATE_RESOURCE":           {Class: Warning},
	"PLATFORM_CONFLICT":            {Class: Warning},
	"CONTROLLER_CREATED":           {Class: Warning},
	"OWNER_NOT_EXPORTED":           {Class: Warning},
	"DEFAULT_ACTIVATION_POLICY":    {Class: Warning},
	"MANAGER_NOT_FOUND":            {Class: Warning},
	"AZURE_PROXY_SIDECAR_ON":       {Class: Warning},
	"AZURE_PROXY_SIDECAR_REJECTED": {Class: Warning},
	"PLATFORM_OBJECT_CHANGED":      {Class: Warning},
	"ARGOCD_TRACKING_ID_MISMATCH":  {Class: Warning},

	// shown by a section of their own
	"PLATFORM":                    {Class: Elsewhere, Why: "the summary's Platform line and README.md"},
	"PLATFORM_EVIDENCE_LIMITED":   {Class: Elsewhere, Why: "the summary's Platform line says the platform wasn't certain enough"},
	"BEING_DELETED":               {Class: Elsewhere, Why: "the summary's count of resources being deleted"},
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
