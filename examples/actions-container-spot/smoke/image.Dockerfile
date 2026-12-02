# Build only on a trusted native AMD64 image builder. Supply a reviewed AL2023
# digest via BASE_IMAGE. Dependency installation is image-bake coverage, not smoke.
ARG BASE_IMAGE
FROM ${BASE_IMAGE}
RUN test "$(uname -m)" = x86_64 \
    && dnf install -y gcc binutils git tar gzip nodejs22 curl findutils glibc-common grep coreutils \
    && dnf clean all \
    && node --version && gcc --version && git --version \
    && for tool in gcc readelf git node curl tar gzip grep ldd uname sh; do command -v "$tool" || exit 1; done
COPY --chmod=0555 dockerfile-action/entrypoint.sh /entrypoint.sh
COPY --chmod=0555 dockerfile-action/post.sh /post.sh
ENTRYPOINT ["/entrypoint.sh"]
