#!/usr/bin/env bash
# Only CI's synthetic metadata fixtures use this CLI. Repository integrations
# keep their own reviewed Hugo pin. Checksums are from the official release.
set -euo pipefail
[[ "$(uname -s)" == Linux ]] || { echo 'This test installer requires Linux' >&2; exit 1; }
case "$(uname -m)" in
  x86_64) arch=amd64; checksum=841a5462853aefc9942e4de1e8a5d75584b6a5181941e6ad3f1d745190e03cd8 ;;
  aarch64) arch=arm64; checksum=6f57f13bc47c000c0d36c7f5a446d6c06f7956d8e102cc2a13735e0c0225b2d2 ;;
  *) echo 'Unsupported Hugo test architecture' >&2; exit 1 ;;
esac
: "${RUNNER_TEMP:?Run on a disposable CI worker}"
: "${GITHUB_PATH:?GitHub Actions path file is required}"
task_dir=$(mktemp -d "$RUNNER_TEMP/sluicework-hugo.XXXXXX")
trap 'rm -f "$task_dir/archive.tar.gz"' EXIT
curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --tlsv1.2 \
  "https://github.com/gohugoio/hugo/releases/download/v0.170.1/hugo_0.170.1_linux-${arch}.tar.gz" -o "$task_dir/archive.tar.gz"
printf '%s  %s\n' "$checksum" "$task_dir/archive.tar.gz" | sha256sum --check --status
tar -xzf "$task_dir/archive.tar.gz" -C "$task_dir" hugo
printf '%s\n' "$task_dir" >> "$GITHUB_PATH"
