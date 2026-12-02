#!/bin/sh
set -eu
test "$(uname -m)" = x86_64
test "$1" = "$INPUT_MESSAGE"
printf 'Synthetic smoke main: %s\n' "$1"
printf 'result=%s\n' "$1" >> "$GITHUB_OUTPUT"
if [ "$2" = true ]; then exit 7; fi
