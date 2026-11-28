# Filament hub: design

Status: phase 1.

The hub joins Prusa Connect Local (the printers) to Spoolman (the spools). Spoolman stays the spool database: the hub keeps no spool list of its own, only what it needs to book usage safely.

Built against Connect Local `v0.1.0-beta.1` (commit `b194cb8`). Docs read: <https://beta.prusa3d.com/connect-local/docs/0.1.0-beta.1/>, mainly *Adapters, modules and runtimes*, *Writing a service module*, *Write your first module*, *Module slots*, *Event types* and the Go SDK reference.

## 1. How it plugs in

Connect has three runtimes for an extension:

| runtime | what it is | fits the hub? |
|---|---|---|
| `builtin` | Go compiled into the server binary | No. Connect refuses a module at this runtime ("a module runs as service"), and it would tie the hub to the server image. |
| `service` | our own binary, launched and supervised by Connect, talking JSON-RPC over stdin/stdout | **Yes.** It gets a route mount, a record store, the event stream, device reads, and pages in the web app. |
| `script` | an expression in the config file, sinks only | No. No state, no loops, no requests. |

The hub is a **service module**, installed with `prusa-connect module add` into Connect's modules directory. It is not part of the server image: it installs as a plugin, and updating it is a new release plus `module add`, with no rebuild of Connect.

Written in **Go** on Connect's own SDK (`sdk/wire`, `wirerpc`, `busapi`, `deviceapi`, `stateapi`, `routesapi`), the same as the Bambu driver. The SDK is unpublished, so `go.mod` points at a checkout of the pinned tag with a `replace` line.

What Connect gives the hub:

- **Events** through `bus.subscribe`: `device.job.started` and `device.job.settled` (once per print, replayed after a restart from a saved cursor), `device.telemetry.sampled` (the tool tree, including odometers and the loaded material; newest value only, not replayed) and `device.presence.changed` / `device.departed`.
- **Device reads**: `device.get` / `device.list` for the whole state tree, and `device.jobs` for the print on the bed.
- **A record store**: key/value pairs in the module's own namespace in Connect's database, 8 MiB by default.
- **A route mount** at `/api/v1/modules/com.github.aux.alfo.filament-hub/`. Connect checks who is calling before the hub sees the request.
- **UI slots**: a sidebar page and a line on each printer card.

The hub needs the `observe` permission (to read printers and subscribe as itself), `check operate` (to ask whether a person may operate a printer before they pick a spool for its print) and one egress entry, to the Spoolman URL in its settings. Every route answers only for the printers the person may observe, asked of Connect with `access.check` and kept for 30 seconds.

## 2. Where state lives

In **Connect's record store**. Spoolman holds the spools and the grams. The hub keeps only:

| key | holds |
|---|---|
| `state` | one JSON value: the event cursor, each printer's driver and state, each tool's last odometer reading (value, reset id, time) and what is loaded, the prints not yet booked with the millimetres gathered per spool, and the AMS remain % last booked per Bambu spool |
| `booking/<job_id>-<n>` | one booking: print, spool key, amount, state (`pending`, `sending`, `sent`, `unmatched`, `shadow`), spool id, note. Sent and shadow bookings are pruned after 90 days |

The counting state is one record so the readings and the totals they feed are always saved together.

That is well inside 8 MiB: a print takes a few hundred bytes.

## 3. The page in Connect

Three contributions:

- **A "Filament" page** in the sidebar: recent prints with what was booked and to which spool; **unmatched** prints, each with a spool picker to book it by hand; and the **shadow** numbers for printers in shadow mode, to compare with another tool before the hub takes over.
- **A "Spools" page**: every spool in Spoolman (not archived), with search, filters by material, location and "on a printer", grams left with a bar, which printer or AMS tray it's loaded on, whether it has a tag, and when it was last used. It reads Spoolman through the hub, so there's no need to open Spoolman to see the spools. Each row has **Edit** for quick changes: the location, grams left (after weighing; Spoolman works out used weight from the spool's full weight), and Archive (asks twice). The hub passes each edit to Spoolman with `PATCH /spool/{id}` and keeps nothing itself, so Spoolman stays the spool database. Anything else (new spools, filaments, tags) is still done in Spoolman.
- **One line on each printer card** in the printer listing: the spool loaded and grams left, e.g. `Prusament PETG Galaxy Black · 742 g`. "No spool matched" when the tag isn't in Spoolman.

The page reads the hub's own routes through `host.client`, with the browser's session. It holds no token. Anyone who can open Connect can edit spools from the Spools page, the same as anyone who can reach Spoolman.

## 4. Phase 1: booking real usage

### Prusa printers (Core One and other xBuddy printers)

Firmware 8.0.0 on the Core One reports, per tool, through xBuddy:

- `/tools/0/material_package_instance/uuid`: the instance UUID of the loaded OpenPrintTag. The hub matches it against the Spoolman spool extra field `opentag_instance_uuid`.
- `/tools/0/odometer_e`: millimetres extruded, counting up. `/tools/0/odometer_id` changes when the odometers are reset.

The hub books the **millimetres extruded during the print** with `PUT /api/v1/spool/{id}/use {"use_length": mm}`. Spoolman turns that into grams from the filament's diameter and density.

It does not use `consumed_weight`, which counts whole grams only (a test cube: `odometer_e` 154 → 1383 mm, about 3.7 g of PETG, while `consumed_weight` went 0 → 3).

**How it counts.** The hub follows each tool's odometer while a print is open and adds every increase to the spool loaded at that moment:

1. `job.started` opens the print on that device. Connect stamps it when it writes the print's row, a moment after the printer began, so extrusion since `/state` went to PRINTING (or in the minute before the frame) is claimed by the print.
2. Each odometer sample: `delta = new − last`. If the print is open and `delta > 0`, the delta goes to the spool loaded on that tool. A negative delta or a new `odometer_id` is a reset: the hub takes the new value as its baseline and adds nothing.
3. `job.settled` closes the print. Ten seconds later (the last odometer frame can follow the job frame) the hub reads the printer's state tree once more, so the final reading counts even if no frame carried it, and books each spool's total.

Following the print, instead of subtracting end from start, means a filament change mid-print (M600 with a new tagged spool) books each spool for its own part.

**The PAUSED quirk.** Firmware 8.0.0 reports PAUSED while it heats for a print. The hub doesn't use printer state at all: prints open and close on `job.started` / `job.settled`, so a heating "pause" changes nothing.

### Bambu printers (with a Bambu driver for Connect)

A Bambu driver for Connect puts each AMS tray at `/tools/<head>.<unit>.<tray>` and writes:

- `/bambu/trays/<tool>/tag_uid`: the RFID chip UID. The hub matches it against Spoolman's spool tags (`/spool/{id}/tag`).
- `/tools/<tool>/material_package_instance/uuid`: Bambu's `tray_uuid`. As a fallback, the hub matches it against the spool extra field `tag` (setting `bambu_uuid_field`), where some Bambu-to-Spoolman tools store it.
- `/bambu/trays/<tool>/remain_percent`: what is left, which the AMS only measures on a tagged Bambu spool.

Bambu printers report no extrusion counter. Usage is the **change in AMS remain %**, booked as `use_weight`: `(last booked % − % now) × full weight` (`material_package_instance/actual_netto_full_weight`, or the spool's full weight in Spoolman). The hub remembers, per spool, the remain % it last booked, and books from there when a print settles. The AMS reports whole percent, about 10 g on a 1 kg spool, so a small print may book nothing; the next print that moves the reading books the whole drop since the last booking. Over a spool's life every percent is booked exactly once. A spool that reads higher than before (a fresh spool in the tray) starts a new baseline.

### Who books what: never double-book

For each printer, exactly one writer books usage. If another tool already books a printer's usage into Spoolman, put that printer family on `shadow` (`prusa_mode` or `bambu_mode`): the hub then records what it would book, shows it on the Filament page and sends nothing. Once the shadow numbers match the other tool's for a while, switch the other tool off and the mode to `book`. A print open across the switch is booked by whichever writer is active when it **settles**.

A scale that weighs spools and writes Spoolman's used weight is not a second writer: a weighing replaces the used weight outright, which is correct after any booking.

### Awkward cases

| case | what the hub does |
|---|---|
| **No matched spool** (no tag, or a tag not in Spoolman) | Keeps the millimetres or grams as an **unmatched** booking. The page lists it with a spool picker; picking a spool books it. Nothing is lost and nothing is guessed. |
| **Cancelled or failed print** | Books what was really extruded up to the stop: the odometer only counts what went through the nozzle. Same for Bambu: the remain % at the end is what's left. |
| **Connect restarts mid-print** | Connect keeps the print open and doesn't publish `job.started` again. The hub (restarted with it) loads its open print and odometer readings from the record store and carries on; the first sample after the restart adds everything extruded meanwhile. |
| **The hub restarts or falls behind** | It resumes the event stream from its saved cursor, so no start or end is missed. If Connect can no longer resume it (`resync`, which is what a restart of Connect itself gives), the hub drops the cursor, subscribes again from the head, and reads every printer's state and `device.jobs` to open or close prints from that. (Connect beta.1 sends nothing more on a stream after a resync window, so the new subscription is needed, not only tidier.) |
| **The hub missed a whole print** (down from before its start to after its end) | The replayed `job.started` and `job.settled` open and close it, and the read at booking time books the odometer's increase since the hub's last reading. If another print has already started meanwhile, that extrusion goes to whichever print is open: the total on the spool is right, the split between the two prints may not be. |
| **Printer off at its plug** | Connect reports it departed or unreachable. That is not a fault and the hub raises nothing. An open print stays open; when the printer returns, Connect settles it (as `unknown` if the power was cut) and the hub books what the odometer or AMS shows. A printer that is off with no print open is simply idle. |
| **Spoolman unreachable** | The booking stays `pending` and is retried with backoff. Connect and the printers are unaffected. |
| **Did the booking go through?** | `PUT /use` isn't idempotent. The hub writes `sending` before the call and `sent` after it. A `sending` booking found after a crash is checked against the spool's `last_used` time in Spoolman: newer than the attempt means it was booked; otherwise it's sent again. |

## 5. Settings

| key | default | what it does |
|---|---|---|
| `spoolman_url` | none, required | Where Spoolman is, such as `http://spoolman.local:7912`. Required with no default, so no install books anywhere until somebody says where. |
| `bambu_mode` | `shadow` | `shadow` records Bambu printers' usage without booking it; `book` books it. Shadow by default, because Bambu users often have another tool booking already. |
| `prusa_mode` | `book` | The same for Prusa printers, so a test install can run with nothing booked. |
| `opentag_field` | `opentag_instance_uuid` | The Spoolman spool extra field that holds an OpenPrintTag's instance UUID. |
| `bambu_uuid_field` | `tag` | The extra field that holds a Bambu tray UUID. |

There are no secrets: Spoolman has no login of its own.

## 6. Testing

- **Unit tests** of the counting rules from recorded tool-tree samples: the cube (154 → 1383 mm), a filament change, odometer reset, cancel, unmatched, the hub restarting mid-print, a missed print, Bambu remain % with carried fractions, and shadow mode.
- **A run against our own copies**: Connect Local `v0.1.0-beta.1` from source with its printer simulator, and Spoolman 0.27.1, both on this Mac. Never the live Connect, Spoolman or printers.

## 7. What the test rig found

- Connect stamps `job.started` about a second after the printer reports PRINTING; the first odometer frames of a print come before it. Handled (step 1 above).
- After a Connect restart, a stale cursor gets one resync window and then silence. Handled (resubscribe from the head).
- Right after a Connect restart, the simulator's next print got no job row in Connect at all (no `job.started`, nothing in job history), so there was nothing to book. Seen only with the simulator; worth watching on the real printers after Connect restarts.

## 8. Later

- Other spool back ends beside Spoolman. First candidate: Prusa's Materials extension (`com.github.aux.prusa3d.materials`), which keeps its own spools and counts Prusa printers' odometers itself, but not Bambu printers. A Materials back end would book only what Materials doesn't count. Decided 2026-11-27: the hub stays on Spoolman, and Materials is a later back end, not a dependency.
- Weights from a scale, and tags across both brands.

## 9. Installing

See `docs/install.md`. The hub ships as a release: `module.yaml`, one binary per platform, the UI bundle and `checksums.txt`.
