module github.com/alfo/filament-hub

go 1.26.11

require github.com/prusa3d/prusa-connect/sdk v0.0.0

// The sdk has no published version yet. .core is a checkout of Connect Local
// at the tag the extension is built against (scripts/fetch-core.sh makes it).
replace github.com/prusa3d/prusa-connect/sdk => ./.core/sdk
