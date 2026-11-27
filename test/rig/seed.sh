#!/bin/sh
# Seeds our own Spoolman (never one in use) with the spool the simulated
# Core One has loaded: Prusament PETG, 1000 g, OpenPrintTag uuid $SIM_MATERIAL_UUID.
set -eu
SM=${SPOOLMAN_TEST_URL:-http://127.0.0.1:17912}
case $SM in *127.0.0.1*|*localhost*) ;; *) echo "refusing a Spoolman that is not on this machine: $SM" >&2; exit 1;; esac
UUID=${SIM_MATERIAL_UUID:-7f3c2a10-0b6e-4c1d-9a55-3e2f1d0c8b77}
post() { curl -sf -X POST "$SM/api/v1$1" -H 'content-type: application/json' -d "$2"; }
post /field/spool/opentag_instance_uuid '{"name":"OpenPrintTag instance","field_type":"text"}' >/dev/null
VENDOR=$(post /vendor '{"name":"Prusament"}' | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["id"])')
FIL=$(post /filament "{\"name\":\"PETG Galaxy Black\",\"material\":\"PETG\",\"vendor_id\":$VENDOR,\"density\":1.27,\"diameter\":1.75,\"weight\":1000}" | python3 -I -c 'import json,sys;print(json.load(sys.stdin)["id"])')
post /spool "{\"filament_id\":$FIL,\"initial_weight\":1000,\"location\":\"Core One\",\"extra\":{\"opentag_instance_uuid\":\"\\\"$UUID\\\"\"}}" | python3 -I -c 'import json,sys;s=json.load(sys.stdin);print("spool",s["id"],"used",s["used_weight"],"g")'
