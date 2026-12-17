# the setdrift-agent image, the static binary on distroless, no shell or package manager, running as a non-root user
# GoReleaser builds it for linux/amd64 and linux/arm64 from .goreleaser.yaml, putting each binary under its platform's directory
# the base is pinned to a digest so the same commit builds the same image
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETPLATFORM
COPY LICENSE NOTICE THIRD_PARTY_NOTICES /usr/share/doc/setdrift-agent/
COPY $TARGETPLATFORM/setdrift-agent /usr/bin/setdrift-agent
USER 65532:65532
ENTRYPOINT ["/usr/bin/setdrift-agent"]

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
