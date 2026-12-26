# known gap: fields main has that gatekeeper-v0.1.1 refuses with extra-field (#223, #225, #239, #302, #308, #328, #417)
# a main-built agent with this gatekeeper locks down on its first snapshot; the gatekeeper-v0.2.0 release closes it
# once the chart pins gatekeeper-v0.2.0 and make gatekeeper-schema records it, delete this file
# add nothing here: a new field needs a new gatekeeper, not an entry in this list
setdrift.snapshot.v1alpha1.Finding 4 namespace string
setdrift.snapshot.v1alpha1.Finding 5 count int32
setdrift.snapshot.v1alpha1.Finding 6 kinds repeated string
setdrift.snapshot.v1alpha1.Finding 7 names repeated string
setdrift.snapshot.v1alpha1.KustomizeOrigin 1 path string
setdrift.snapshot.v1alpha1.KustomizeOrigin 2 repo string
setdrift.snapshot.v1alpha1.KustomizeOrigin 3 ref string
setdrift.snapshot.v1alpha1.ListedType 1 group string
setdrift.snapshot.v1alpha1.ListedType 2 kind string
setdrift.snapshot.v1alpha1.Profile 10 workload_identity repeated string
setdrift.snapshot.v1alpha1.Profile 11 node_pools repeated setdrift.snapshot.v1alpha1.ProfileNodePool
setdrift.snapshot.v1alpha1.Profile 7 ingress_classes repeated setdrift.snapshot.v1alpha1.ProfileClass
setdrift.snapshot.v1alpha1.Profile 8 gateway_classes repeated setdrift.snapshot.v1alpha1.ProfileClass
setdrift.snapshot.v1alpha1.Profile 9 csi_drivers repeated string
setdrift.snapshot.v1alpha1.ProfileClass 1 name string
setdrift.snapshot.v1alpha1.ProfileClass 2 controller string
setdrift.snapshot.v1alpha1.ProfileClass 3 default bool
setdrift.snapshot.v1alpha1.ProfileNodePool 1 name string
setdrift.snapshot.v1alpha1.ProfileNodePool 2 taints repeated string
setdrift.snapshot.v1alpha1.ProfileNodePool 3 pod_cidrs repeated string
setdrift.snapshot.v1alpha1.ProfileNodePool 4 spot optional bool
setdrift.snapshot.v1alpha1.ProfileNodePool 5 spot_varies bool
setdrift.snapshot.v1alpha1.ProfileNodePool 6 labels repeated string
setdrift.snapshot.v1alpha1.ProfileNodePool 7 labels_read bool
setdrift.snapshot.v1alpha1.Provenance 4 sources repeated setdrift.snapshot.v1alpha1.SourceCoordinates
setdrift.snapshot.v1alpha1.Provenance 5 origin setdrift.snapshot.v1alpha1.KustomizeOrigin
setdrift.snapshot.v1alpha1.ReadScope 6 listed repeated setdrift.snapshot.v1alpha1.ListedType
setdrift.snapshot.v1alpha1.ReadScope 7 skipped repeated setdrift.snapshot.v1alpha1.SkippedType
setdrift.snapshot.v1alpha1.SkippedType 1 group string
setdrift.snapshot.v1alpha1.SkippedType 2 kind string
setdrift.snapshot.v1alpha1.SkippedType 3 reason enum setdrift.snapshot.v1alpha1.SkipReason
setdrift.snapshot.v1alpha1.SourceCoordinates 1 tool string
setdrift.snapshot.v1alpha1.SourceCoordinates 2 repo_url string
setdrift.snapshot.v1alpha1.SourceCoordinates 3 path string
setdrift.snapshot.v1alpha1.SourceCoordinates 4 chart string
setdrift.snapshot.v1alpha1.SourceCoordinates 5 target_revision string
setdrift.snapshot.v1alpha1.SourceCoordinates 6 revision string
setdrift.snapshot.v1alpha1.SourceCoordinates 7 renderer string
setdrift.snapshot.v1alpha1.SourceCoordinates 8 options map string string
setdrift.snapshot.v1alpha1.SourceCoordinates 9 ref string
setdrift.snapshot.v1alpha1.Unread 4 reason enum setdrift.snapshot.v1alpha1.UnreadReason
