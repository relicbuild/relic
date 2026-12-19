#!/usr/bin/env bash
set -euo pipefail

JF_VERSION=2.138.1

case "$(uname -s)-$(uname -m)" in
  Linux-x86_64)
    platform=linux-amd64
    sha256=603a6ef1cd322ec95e10a9a5939edf64b17b7cdea1ba53b863331e43ad701975 ;;
  Linux-aarch64 | Linux-arm64)
    platform=linux-arm64
    sha256=9171844cc1acc540c240895edb06e0f10a5f8da80e2eab203ac2427b6b259cc9 ;;
  Darwin-arm64)
    platform=mac-arm64
    sha256=092b3fc7c3b67abaf0630161441cf855ed240764203cd58f8cff1b152672a1cb ;;
  *) echo "jf.sh: unsupported platform $(uname -s)-$(uname -m)" >&2; exit 1 ;;
esac

dir="${XDG_CACHE_HOME:-$HOME/.cache}/relic/jf/$JF_VERSION/$platform"
if [[ ! -x "$dir/jf" ]]; then
  mkdir -p "$dir"
  tmp="$(mktemp "$dir/jf.XXXXXX")"
  trap 'rm -f "$tmp"' EXIT
  curl -fsSL --connect-timeout 30 --max-time 600 -o "$tmp" \
    "https://releases.jfrog.io/artifactory/jfrog-cli/v2-jf/$JF_VERSION/jfrog-cli-$platform/jf"
  if command -v sha256sum >/dev/null; then sum=(sha256sum); else sum=(shasum -a 256); fi
  got="$("${sum[@]}" "$tmp" | cut -d' ' -f1)"
  [[ "$got" == "$sha256" ]] || { echo "jf.sh: $platform download has SHA-256 $got" >&2; exit 1; }
  chmod 0755 "$tmp"
  mv "$tmp" "$dir/jf"
fi
echo "$dir/jf"
