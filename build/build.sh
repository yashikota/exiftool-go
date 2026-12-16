#!/bin/bash
# Builds exiftool.wasm, the matching exiftool command-line script and
# manifest.json into internal/wasmperl/assets.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
OUTPUT_DIR="$PROJECT_DIR/internal/wasmperl/assets"

PERL_VERSION="${PERL_VERSION:-5.42.0}"
EXIFTOOL_VERSION="${EXIFTOOL_VERSION:-13.69}"

echo "Building exiftool.wasm..."
echo "  Perl version:    $PERL_VERSION"
echo "  ExifTool version: $EXIFTOOL_VERSION"

docker build \
    --build-arg PERL_VERSION="$PERL_VERSION" \
    --build-arg EXIFTOOL_VERSION="$EXIFTOOL_VERSION" \
    -t exiftool-wasm-builder \
    "$SCRIPT_DIR"

echo "Extracting artifacts..."
mkdir -p "$OUTPUT_DIR"
docker run --rm --user "$(id -u):$(id -g)" -v "$OUTPUT_DIR:/output" exiftool-wasm-builder

echo "Done:"
ls -lh "$OUTPUT_DIR"
cat "$OUTPUT_DIR/manifest.json"
