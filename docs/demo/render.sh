#!/usr/bin/env bash
# Renders the demo GIF from docs/demo/llm-extract.tape.
#
# What it defends: the tape sets `Set FontFamily "JetBrains Mono"`, but vhs does
# not fail when that font is missing — it silently records with a fallback serif
# font, and a demo GIF shipped that way. This script checks the font is actually
# installed (and that vhs, ttyd and ffmpeg are on PATH) before anything is
# recorded, then builds the binary the tape runs and renders from the
# repository root.
#
# It rewrites docs/demo/llm-extract.gif. See docs/demo/README.md and
# docs/release-checklist.md; the tape's commands themselves are checked without
# vhs by tests/e2e/demo_test.go.
set -euo pipefail

cd "$(dirname "$0")/../.."

die() {
  printf 'render.sh: %s\n' "$*" >&2
  exit 1
}

for tool in vhs ttyd ffmpeg; do
  command -v "$tool" >/dev/null 2>&1 \
    || die "$tool is not on PATH; docs/demo/README.md lists how to install it"
done

command -v fc-list >/dev/null 2>&1 \
  || die "fc-list is not on PATH: fontconfig is needed to check for the font"

# fc-list lists every installed family, several names per line. An exact match
# on one name is the proof the tape's font is present.
if ! fc-list : family | tr ',' '\n' | grep -qx 'JetBrains Mono'; then
  die 'the font "JetBrains Mono" is not installed, so vhs would silently record the demo in a fallback serif font; install it first (docs/demo/README.md lists how)'
fi

make build

exec vhs docs/demo/llm-extract.tape
