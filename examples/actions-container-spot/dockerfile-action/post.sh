#!/bin/sh
set -eu
printf 'Synthetic container action post entrypoint ran\n'
printf 'post\n' >> "$GITHUB_WORKSPACE/container-action-post"
