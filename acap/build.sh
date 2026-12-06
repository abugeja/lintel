#!/bin/sh
# Build the Lintel ACAP (.eap) into ./build. Needs Docker.
set -eu
cd "$(dirname "$0")/.."
version=$(sed -n 's/.*"version": "\(.*\)".*/\1/p' acap/app/manifest.json | head -1)
docker build -f acap/Dockerfile --build-arg VERSION="$version" -t lintel-acap .
rm -rf build && mkdir -p build
id=$(docker create lintel-acap)
docker cp "$id:/opt/app/." build/
docker rm "$id" >/dev/null
ls -1 build/*.eap
