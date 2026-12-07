#!/bin/sh
# Build the Lintel ACAP (.eap) into ./build. Needs Docker.
# For a package to send to Axis's signing service, set ACAP_VENDOR to the email
# of the Axis account that signs it:  ACAP_VENDOR=you@example.com sh acap/build.sh
set -eu
cd "$(dirname "$0")/.."
version=$(sed -n 's/.*"version": "\(.*\)".*/\1/p' acap/app/manifest.json | head -1)
docker build -f acap/Dockerfile --build-arg VERSION="$version"   --build-arg ACAP_VENDOR="${ACAP_VENDOR:-}" -t lintel-acap .
rm -rf build && mkdir -p build
id=$(docker create lintel-acap)
docker cp "$id:/opt/app/." build/
docker rm "$id" >/dev/null
ls -1 build/*.eap
