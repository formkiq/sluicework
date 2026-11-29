# Replace the placeholder in the private trial repository before building.
FROM public.ecr.aws/amazonlinux/amazonlinux:2023@sha256:REVIEWED_AL2023_DIGEST
COPY entrypoint.sh /entrypoint.sh
COPY post.sh /post.sh
RUN chmod 0555 /entrypoint.sh /post.sh
ENTRYPOINT ["/entrypoint.sh"]
