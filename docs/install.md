# Installing Filament Hub

## Before you install

1. **A record backend in Connect.** The hub keeps its state in Connect's record store, so Connect needs a `db` resource, or the hub won't start (`RESOURCE_RECORDS_UNSERVED`). If `GET /api/v1/resources` lists no `db:…` instance, add one to Connect's `config.yaml` and restart Connect:
   ```yaml
   resources:
     db:
       records:
         type: sqlite
         enabled: true
         config:
           path: /config/config.d/records.db   # anywhere on persistent storage
   ```
2. **Modules on persistent storage.** In a container, keep Connect's modules directory (`core.modules`) on a volume, or an install is lost when the container is recreated.
3. **Spoolman 0.27 or later**, reachable from the Connect host.

## Spoolman

The hub reads spools, books each print with `PUT /spool/{id}/use`, and, when you save an edit on the Spools page, calls `PATCH /spool/{id}`. It creates no fields or spools.

- **Prusa spools with an OpenPrintTag** match by the spool extra field `opentag_instance_uuid` (setting `opentag_field`). Create it in Spoolman as a text field on spools, and fill in each spool's OpenPrintTag instance UUID.
- **Bambu spools** match by the RFID tag linked to the spool in Spoolman, then by the extra field `tag` (setting `bambu_uuid_field`) holding the tray UUID.

A print whose spool doesn't match is kept, and shows under **Prints with no spool** on the Filament page, where one click books it onto a spool you pick.

## Install

From **Extensions** in Connect: switch on *Show community extensions*, find Filament Hub and install it. Connect shows what it asks for first: `observe` (read the printers and follow their events), `check operate` (ask whether a person may operate a printer before they pick a spool for its print) and a connection to the Spoolman address you set.

Or from a release, with the CLI:

```bash
prusa-connect module add github.com/alfo/filament-hub@<version> -from <release directory> -approve
```

Without `-approve` the extension is installed switched off.

## Settings

| key | default | what it does |
|---|---|---|
| `spoolman_url` | required | Where Spoolman is, such as `http://spoolman.local:7912`. The hub refuses to start without it. |
| `prusa_mode` | `book` | `book` books Prusa printers' usage; `shadow` only counts it. |
| `bambu_mode` | `shadow` | The same for Bambu printers. Shadow by default, in case another tool already books them. |
| `opentag_field` | `opentag_instance_uuid` | The Spoolman spool extra field that holds an OpenPrintTag's instance UUID. |
| `bambu_uuid_field` | `tag` | The Spoolman spool extra field that holds a Bambu tray UUID. |

**Never double-book.** If another tool already books a printer family, leave that mode on `shadow`. The Filament page then shows what the hub would have booked, so you can compare before switching the other tool off and the mode to `book`.

## Check it works

- The extension's resource shows `state: ready`, and its log says `filament-hub <version> is serving`, then `following the event stream`. One `lost continuity` line after a Connect restart is normal.
- **Filament** and **Spools** pages appear in the sidebar, and each printer card has a line such as `Prusament PETG Galaxy Black · 742 g`.
- After a print, the Filament page lists it as booked (or counted, in shadow mode), and the spool's used weight in Spoolman went up.

## Things that are normal

- **A printer off at its plug**: Connect marks it away. Any open print stays open and is booked when the printer returns.
- **Spoolman down**: bookings wait as "Waiting for Spoolman" and go through when it's back.
- **Core One "PAUSED" while heating** (firmware 8.0.0): ignored. The hub counts the odometer, not the printer state.

## Update and remove

- Update from Extensions, or `module add …@<new version>`. The state and pending bookings stay in Connect's record store.
- Remove: `prusa-connect module remove sink:filament-hub`. What was booked stays in Spoolman.
