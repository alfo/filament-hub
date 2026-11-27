# Filament Hub

A [Prusa Connect Local](https://github.com/prusa3d/prusa-connect) extension that books the filament each print really used onto its spool, and lets you see and edit your spools without leaving Connect.

Spools live in [Spoolman](https://github.com/Donkie/Spoolman) today. The hub keeps no spool list of its own, and is written so other spool back ends can be added later.

## What it does

- **Books real usage after every print.** On Prusa printers (Core One, firmware 8.0.0) it follows the extruder odometer and books the millimetres extruded; Spoolman turns them into grams. On Bambu printers (with a Bambu driver for Connect) it books the change in the AMS remain %.
- **Matches the spool by its tag.** An OpenPrintTag's instance UUID, matched against a Spoolman spool extra field, or a Bambu RFID tag, matched against Spoolman's spool tags.
- **Handles the awkward cases.** Cancelled prints book what was really extruded. A mid-print filament change books each spool for its own part. Restarts of Connect or the hub lose nothing. A printer switched off at the plug is not an error. A print with no matched spool waits on the page until you pick one.
- **Never double-books.** Put a printer family on `shadow` while another tool books it, compare the numbers, then switch.
- **A Filament page** with recent prints, what was booked, and prints waiting for a spool.
- **A Spools page** listing every spool: grams left, where it's loaded, when it was last used. Search and filter, and edit a spool's location or grams left, or archive it.
- **A line on each printer card** with the loaded spool and grams left.

## Install

You need Connect Local `0.1.0-beta.1` or later with a record backend (`db`) configured, and a Spoolman 0.27 or later the Connect host can reach.

Install it from **Extensions** in Connect (switch on *Show community extensions*), or from a release with the CLI:

```bash
prusa-connect module add github.com/alfo/filament-hub@<version> -from <release directory> -approve
```

Then set `spoolman_url` in the extension's settings. See [docs/install.md](docs/install.md) for the details and every setting.

## How it counts

[docs/design.md](docs/design.md) explains how the hub follows prints, what it stores, and each awkward case.

## Development

```bash
make core      # fetch the pinned Prusa Connect checkout into .core/
make check     # Go vet and tests, the UI's lint, types and build
make release   # the release directory, in release/
```

The SDK and the `@prusa` UI packages are not published yet, so both halves build against the checkout in `.core/`.

`test/rig/` runs the hub against your own Connect (built from source, with its printer simulator patched by `connect-sim.patch`) and your own Spoolman, both on 127.0.0.1. Never point it at a Connect or Spoolman in use.

## Licence

MIT. See [LICENSE](LICENSE).
