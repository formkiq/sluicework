#!/bin/sh
set -eu
test "$(uname -m)" = x86_64
test "$1" = "$INPUT_MESSAGE"
printf 'Synthetic action log: %s\n' "$1"
printf 'result=%s\n' "$1" >> "$GITHUB_OUTPUT"
printf '%s\n' "$1" > "$GITHUB_WORKSPACE/container-action-result"
if [ "$2" = true ]; then exit 7; fi
