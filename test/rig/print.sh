#!/bin/sh
# Runs one print on the rig's simulated Core One and checks that the hub booked
# exactly the odometer's increase on the spool in the rig's Spoolman.
# Usage: test/rig/print.sh [cancel-after-seconds]
set -eu
CONNECT=http://127.0.0.1:18080
SM=http://127.0.0.1:17912
HUB=$CONNECT/api/v1/modules/com.github.aux.alfo.filament-hub
DEV=$(curl -sf "$CONNECT/api/v1/devices" | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["items"][0]["id"])')
odo() { curl -sf "$CONNECT/api/v1/devices/$DEV" | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["state"]["/tools/0/odometer_e"])'; }
used() { curl -sf "$SM/api/v1/spool/$1" | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["used_length"])'; }
SPOOL=$(curl -sf "$HUB/status" | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["devices"][0]["tools"][0]["spool"]["id"])')
cmd() { curl -sf -X POST "$CONNECT/api/v1/devices/$DEV/commands" -H 'content-type: application/json' -d "{\"verb\":\"$1\",\"args\":$2,\"key\":\"$(python3 -I -c 'import uuid;print(uuid.uuid4().hex)')\"}" >/dev/null; }
O0=$(odo); U0=$(used "$SPOOL")
cmd core.command.start_print '{"path":"/usb/tangle.bgcode"}'
if [ $# -gt 0 ]; then sleep "$1"; cmd core.command.stop_print '{}'; fi
# Wait for the print to end and the hub's grace period to pass.
for _ in $(seq 1 60); do
	sleep 2
	S=$(curl -sf "$CONNECT/api/v1/devices/$DEV" | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["state"]["/state"])')
	case $S in PRINTING|PAUSED) ;; *) break;; esac
done
sleep 16
O1=$(odo); U1=$(used "$SPOOL")
python3 -I -c "
o=$O1-$O0; u=$U1-$U0
print(f'odometer +{o:.1f} mm, spool $SPOOL used_length +{u:.1f} mm')
raise SystemExit(0 if abs(o-u) < 0.05 else 1)"
