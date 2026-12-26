# Cloud resources

These objects belong to operators that create and manage real cloud resources,
like an S3 bucket for an ACK Bucket. They aren't in any kustomization.yaml, so
applying the export doesn't apply them.

Applied as they are to a second cluster, its operator would manage the same
resource as the source cluster's: two clusters fighting over one resource, and
deleting the object from either could delete the resource itself.

RESTORE.md's "Cloud resources" step moves each one to the new cluster on
purpose, one controller at a time. For a cluster on another cloud, setdrift
translate asks what to do with each of them.

ACK's AdoptedResource objects aren't moved. RESTORE.md says why.
