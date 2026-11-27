#!/bin/sh
# Builds a release and installs it into the rig's own Connect (127.0.0.1:18080),
# pointed at the rig's own Spoolman. Never run against a Connect in use.
set -eu
cd "$(dirname "$0")/../.."
RIG=${RIG_DIR:?set RIG_DIR to the rig directory}
CONNECT=http://127.0.0.1:18080
REL=$(scripts/release.sh "$(go env GOOS)_$(go env GOARCH)" linux_amd64)
VERSION=$(sed -n 's/^version: *//p' module.yaml)
.core/bin/server module add "github.com/alfo/filament-hub@$VERSION" -config "$RIG/config.yaml" -from "$REL" -approve | head -1
# Restart the core so it reads the record, then write the rig's settings.
pkill -f "bin/server core --config $RIG/config.yaml" || true
sleep 2
SERVER="$(cd .core && pwd -P)/bin/server"
(cd "$RIG" && nohup gtimeout 14400 "$SERVER" core --config "$RIG/config.yaml" < /dev/null >> "$RIG/server.log" 2>&1 &)
for _ in 1 2 3 4 5 6 7 8 9 10; do curl -sf "$CONNECT/api/v1/readiness" >/dev/null && break; sleep 1; done
ETAG=$(curl -s -D - -o "$RIG/res.json" "$CONNECT/api/v1/resources/sink/filament-hub" | sed -n 's/^[Ee][Tt]ag: *//p' | tr -d '\r')
python3 -I -c "
import json,sys; d=json.load(open(sys.argv[1]))
b={k:d[k] for k in ('type','enabled','required','runtime')}
b['config']={'spoolman_url':'http://127.0.0.1:17912'}
print(json.dumps(b))" "$RIG/res.json" > "$RIG/put.json"
curl -sf -X PUT "$CONNECT/api/v1/resources/sink/filament-hub" -H 'content-type: application/json' -H "If-Match: $ETAG" --data @"$RIG/put.json" >/dev/null
echo "installed $VERSION into the rig"
