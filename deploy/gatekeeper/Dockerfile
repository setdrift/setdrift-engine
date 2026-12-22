# the setdrift-gatekeeper image, the static binary on distroless, no shell or package manager, running as a non-root user
# the gatekeeper's own release (.github/workflows/release-gatekeeper.yaml) builds it for linux/amd64 and linux/arm64, putting each binary under its platform's directory
# the base is pinned to a digest so the same commit builds the same image
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETPLATFORM
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/setdrift-gatekeeper/
COPY $TARGETPLATFORM/setdrift-gatekeeper /usr/bin/setdrift-gatekeeper
USER 65532:65532
ENTRYPOINT ["/usr/bin/setdrift-gatekeeper"]

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
