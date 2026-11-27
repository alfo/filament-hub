#!/bin/sh
# Regenerates the page's typed client for the module's routes from openapi.json.
set -eu
cd "$(dirname "$0")/.."
TMP=$(mktemp -d)
(cd .core && go run ./cmd/generate-client-sdk -module -document "$OLDPWD/openapi.json" \
	-namespace com.github.aux.alfo.filament-hub -name filament-hub-client -out "$TMP/client")
(cd "$TMP/client" && npx -y openapi-typescript@7.13.0 openapi.json -o src/generated/module-api.ts)
rm -rf ui/src/client/generated
cp -R "$TMP/client/src/generated" ui/src/client/
rm -rf "$TMP"
