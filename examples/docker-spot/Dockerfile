# Supply a reviewed, digest-pinned public.ecr.aws/amazonlinux/amazonlinux image.
ARG BUILD_IMAGE
FROM ${BUILD_IMAGE}
RUN dnf install -y gcc glibc-devel && dnf clean all
WORKDIR /src
COPY main.c .
RUN mkdir /out && gcc -O2 -Wall -Werror -o /out/bootstrap main.c
ENTRYPOINT ["/out/bootstrap"]
