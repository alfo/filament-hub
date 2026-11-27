#!/bin/sh
# Checks out Connect Local at the tag the extension is built against into .core, for its
# Go SDK (unpublished) and, for the test rig, its server and printer simulator.
set -eu
cd "$(dirname "$0")/.."
TAG=${CORE_TAG:-v0.1.0-beta.1}
[ -e .core ] && { echo ".core exists"; exit 0; }
git clone -q --depth 1 --branch "$TAG" https://github.com/prusa3d/prusa-connect.git .core
echo ".core is Connect Local $TAG"
