package ledger

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

const (
	coreOne = "00000000-0000-4000-8000-00000000c001"
	h2d     = "00000000-0000-4000-8000-00000000b001"
	petg    = "7f3c2a10-0b6e-4c1d-9a55-3e2f1d0c8b77"
	galaxy  = "0aa1b2c3-d4e5-4f60-8172-93a4b5c6d7e8"
)

var t0 = time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)

	return b
}

func odo(l *Ledger, dev string, mm float64, s int) {
	l.Apply(dev, "/tools/0/odometer_e", raw(mm), at(s))
}

func load(l *Ledger, dev, uuid string, s int) {
	l.Apply(dev, "/tools/0/material_package_instance/uuid", raw(uuid), at(s))
}

func settle(t *testing.T, l *Ledger, dev, job, outcome string, end int) []Booking {
	t.Helper()
	l.Settled(dev, job, "cube.bgcode", outcome, at(0), at(end), at(end))
	if due := l.Due(at(end)); len(due) != 0 {
		t.Fatalf("a print is due before its grace period: %v", due)
	}
	due := l.Due(at(end).Add(l.Grace))
	if len(due) != 1 || due[0].ID != job {
		t.Fatalf("due = %v, want %s", due, job)
	}

	return l.Finalize(job, at(end).Add(l.Grace))
}

// The test cube: odometer_e 154 -> 1383 mm on a tagged PETG spool.
func TestCubeBooksTheOdometerDelta(t *testing.T) {
	l := New()
	l.SetDevice(coreOne, "xbuddy", "Core One")
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 154, 0)

	l.Started(coreOne, "job-1", "cube.bgcode", at(1))
	// PAUSED while heating is just state: nothing to do with counting.
	l.Apply(coreOne, "/state", raw("PAUSED"), at(2))
	for i, mm := range []float64{154, 400, 812.5, 1100, 1383} {
		odo(l, coreOne, mm, 10+i)
	}

	got := settle(t, l, coreOne, "job-1", "finished", 60)
	if len(got) != 1 {
		t.Fatalf("bookings = %+v, want one", got)
	}
	b := got[0]
	if b.Key != "opentag:"+petg || b.LengthMM != 1229 || b.State != StatePending || b.Outcome != "finished" {
		t.Fatalf("booking = %+v, want 1229 mm on opentag:%s, pending", b, petg)
	}
	if len(l.Jobs) != 0 {
		t.Fatalf("the print is still open after it was booked")
	}
}

func TestExtrusionOutsideAPrintIsNotBooked(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 100, 0)
	odo(l, coreOne, 180, 5) // loading filament, no print open
	l.Started(coreOne, "job-1", "", at(6))
	odo(l, coreOne, 200, 7)

	got := settle(t, l, coreOne, "job-1", "finished", 8)
	if len(got) != 1 || got[0].LengthMM != 20 {
		t.Fatalf("bookings = %+v, want 20 mm", got)
	}
}

func TestLateSampleInsideGraceStillCounts(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 0, 0)
	l.Started(coreOne, "job-1", "", at(1))
	odo(l, coreOne, 500, 5)
	l.Settled(coreOne, "job-1", "", "finished", at(1), at(9), at(9))
	odo(l, coreOne, 520, 12) // the last frame, after the job frame
	got := l.Finalize("job-1", at(30))
	if len(got) != 1 || got[0].LengthMM != 520 {
		t.Fatalf("bookings = %+v, want 520 mm", got)
	}
}

// M600 with a different tagged spool books each spool for its own part.
func TestFilamentChangeMidPrintSplitsTheBooking(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 1000, 0)
	l.Started(coreOne, "job-1", "", at(1))
	odo(l, coreOne, 1300, 10)
	l.Apply(coreOne, "/tools/0/material_package_instance", raw(nil), at(11))
	odo(l, coreOne, 1350, 12) // unloading: no spool on the tool
	load(l, coreOne, galaxy, 13)
	odo(l, coreOne, 1500, 20)

	got := settle(t, l, coreOne, "job-1", "finished", 30)
	want := map[string]float64{"opentag:" + galaxy: 150, "opentag:" + petg: 300, "": 50}
	if len(got) != 3 {
		t.Fatalf("bookings = %+v, want three", got)
	}
	for _, b := range got {
		if want[b.Key] != b.LengthMM {
			t.Fatalf("%q booked %v mm, want %v", b.Key, b.LengthMM, want[b.Key])
		}
		if b.Key == "" && b.State != StateUnmatched {
			t.Fatalf("untagged extrusion is %s, want unmatched", b.State)
		}
	}
}

func TestOdometerResetIsANewBaseline(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	l.Apply(coreOne, "/tools/0/odometer_id", raw(1), at(0))
	odo(l, coreOne, 9000, 0)
	l.Started(coreOne, "job-1", "", at(1))
	odo(l, coreOne, 9100, 2)
	l.Apply(coreOne, "/tools/0/odometer_id", raw(2), at(3))
	odo(l, coreOne, 5, 3) // after the reset
	odo(l, coreOne, 45, 4)
	odo(l, coreOne, 30, 5) // a reset without a new id
	odo(l, coreOne, 40, 6)

	got := settle(t, l, coreOne, "job-1", "finished", 10)
	if len(got) != 1 || got[0].LengthMM != 150 {
		t.Fatalf("bookings = %+v, want 100+40+10 = 150 mm", got)
	}
}

func TestCancelledPrintBooksWhatWasExtruded(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 0, 0)
	l.Started(coreOne, "job-1", "", at(1))
	odo(l, coreOne, 75.25, 4)
	got := settle(t, l, coreOne, "job-1", "cancelled", 5)
	if len(got) != 1 || got[0].LengthMM != 75.3 || got[0].Outcome != "cancelled" {
		t.Fatalf("bookings = %+v, want 75.3 mm cancelled", got)
	}
}

func TestCancelledWhileHeatingBooksNothing(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 10, 0)
	l.Started(coreOne, "job-1", "", at(1))
	if got := settle(t, l, coreOne, "job-1", "cancelled", 5); len(got) != 0 {
		t.Fatalf("bookings = %+v, want none", got)
	}
}

func TestUntaggedSpoolIsUnmatched(t *testing.T) {
	l := New()
	odo(l, coreOne, 0, 0)
	l.Started(coreOne, "job-1", "", at(1))
	odo(l, coreOne, 300, 2)
	got := settle(t, l, coreOne, "job-1", "finished", 3)
	if len(got) != 1 || got[0].State != StateUnmatched || got[0].LengthMM != 300 {
		t.Fatalf("bookings = %+v, want 300 mm unmatched", got)
	}
}

// The hub (and Connect with it) restarts mid-print: the state comes back from
// the record store and the first reading afterwards covers the gap.
func TestRestartMidPrintCarriesOn(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 154, 0)
	l.Started(coreOne, "job-1", "", at(1))
	odo(l, coreOne, 600, 10)

	stored, err := l.Save()
	if err != nil {
		t.Fatal(err)
	}
	back, err := Load(stored)
	if err != nil {
		t.Fatal(err)
	}
	// Connect does not publish job.started again after its restart.
	back.Started(coreOne, "job-1", "", at(1))
	odo(back, coreOne, 1383, 300)

	got := settle(t, back, coreOne, "job-1", "finished", 400)
	if len(got) != 1 || got[0].LengthMM != 1229 {
		t.Fatalf("bookings = %+v, want 1229 mm", got)
	}
}

func TestSettledWithoutStartIsStillBooked(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 100, 0)
	l.Settled(coreOne, "job-1", "", "unknown", at(1), at(50), at(50))
	odo(l, coreOne, 160, 51) // the final read the hub does at finalize
	got := l.Finalize("job-1", at(70))
	if len(got) != 1 || got[0].LengthMM != 60 || got[0].Outcome != "unknown" {
		t.Fatalf("bookings = %+v, want 60 mm unknown", got)
	}
}

func TestSecondSettleChangesNothing(t *testing.T) {
	l := New()
	l.Started(coreOne, "job-1", "", at(1))
	l.Settled(coreOne, "job-1", "", "finished", at(1), at(5), at(5))
	l.Settled(coreOne, "job-1", "", "failed", at(1), at(6), at(6))
	if l.Jobs["job-1"].Outcome != "finished" {
		t.Fatalf("the second terminal frame changed the outcome")
	}
}

// Two printers print at once and neither gets the other's filament.
func TestPrintersAreKeptApart(t *testing.T) {
	l := New()
	const second = "00000000-0000-4000-8000-00000000c002"
	load(l, coreOne, petg, 0)
	load(l, second, galaxy, 0)
	odo(l, coreOne, 0, 0)
	odo(l, second, 0, 0)
	l.Started(coreOne, "job-c", "", at(1))
	odo(l, coreOne, 100, 2)
	odo(l, second, 999, 2) // Second Core One is not printing
	got := settle(t, l, coreOne, "job-c", "finished", 3)
	if len(got) != 1 || got[0].Key != "opentag:"+petg || got[0].LengthMM != 100 {
		t.Fatalf("bookings = %+v", got)
	}
}

func tray(l *Ledger, tool, uid string, remain float64, s int) {
	l.Apply(h2d, "/bambu/trays/"+tool+"/tag_uid", raw(uid), at(s))
	l.Apply(h2d, "/bambu/trays/"+tool+"/remain_percent", raw(remain), at(s))
}

func TestBambuBooksRemainPercentTimesFullWeight(t *testing.T) {
	l := New()
	l.SetDevice(h2d, DriverBambu, "H2D")
	l.Apply(h2d, "/tools/0.0.1/material_package_instance/actual_netto_full_weight", raw(1000), at(0))
	tray(l, "0.0.1", "A1B2C3D4E5F60708", 80, 0)
	tray(l, "0.0.2", "1122334455667788", 50, 0) // not used by the print
	tray(l, "0.0.3", "0000000000000000", 0, 0)  // untagged: no tag, no %

	l.Started(h2d, "job-b", "plate_1", at(1))
	tray(l, "0.0.1", "A1B2C3D4E5F60708", 77, 100)

	got := settle(t, l, h2d, "job-b", "finished", 200)
	if len(got) != 1 {
		t.Fatalf("bookings = %+v, want one", got)
	}
	if b := got[0]; b.Key != "tag:A1B2C3D4E5F60708" || b.Percent != 3 || b.WeightG != 30 || b.Tool != "0.0.1" {
		t.Fatalf("booking = %+v, want 3%% = 30 g on tag:A1B2C3D4E5F60708", b)
	}
}

// Small prints that don't move the AMS by a whole percent book nothing, and
// the next print that does books the whole drop since the last booking.
func TestBambuSmallPrintsTelescope(t *testing.T) {
	l := New()
	l.SetDevice(h2d, DriverBambu, "")
	tray(l, "0.0.0", "AA", 40, 0)
	for i := range 3 {
		job := "small-" + strconv.Itoa(i)
		l.Started(h2d, job, "", at(10*i+1))
		if got := settle(t, l, h2d, job, "finished", 10*i+5); len(got) != 0 {
			t.Fatalf("print %d booked %+v with no change in %%", i, got)
		}
	}
	l.Started(h2d, "big", "", at(100))
	tray(l, "0.0.0", "AA", 38, 150)
	got := settle(t, l, h2d, "big", "finished", 200)
	if len(got) != 1 || got[0].Percent != 2 || got[0].WeightG != 0 {
		t.Fatalf("bookings = %+v, want 2%% with no full weight", got)
	}
}

func TestBambuSpoolSwappedForAFullerOneIsANewBaseline(t *testing.T) {
	l := New()
	l.SetDevice(h2d, DriverBambu, "")
	tray(l, "0.0.0", "AA", 10, 0)
	tray(l, "0.0.0", "BB", 100, 5) // another spool in the same tray
	l.Started(h2d, "j", "", at(6))
	tray(l, "0.0.0", "BB", 97, 50)
	got := settle(t, l, h2d, "j", "finished", 60)
	if len(got) != 1 || got[0].Key != "tag:BB" || got[0].Percent != 3 {
		t.Fatalf("bookings = %+v, want 3%% on tag:BB", got)
	}
}

func TestBambuFallsBackToTrayUUID(t *testing.T) {
	l := New()
	l.SetDevice(h2d, DriverBambu, "")
	l.Apply(h2d, "/tools/0.0.0/material_package_instance/uuid", raw("D3A1C0FFEE"), at(0))
	if k := l.KeyOf(l.tool(h2d, "0.0.0")); k != "bambu_uuid:D3A1C0FFEE" {
		t.Fatalf("key = %q", k)
	}
}

func TestPathsThatAreNotToolsAreIgnored(t *testing.T) {
	l := New()
	l.Apply(coreOne, "/tools/count", raw(1), at(0))
	l.Apply(coreOne, "/tools/x/odometer_e", raw(1), at(0))
	l.Apply(coreOne, "/job/progress", raw(40), at(0))
	if len(l.Tools) != 0 {
		t.Fatalf("tools = %v", l.Tools)
	}
}

// Connect stamps job.started when it writes the print's row, which can be a
// moment after the first odometer frame of the print.
func TestExtrusionJustBeforeTheJobFrameIsClaimed(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	odo(l, coreOne, 1000, 0)
	odo(l, coreOne, 1100, 5)  // loading, well before the print: not claimed
	odo(l, coreOne, 1460, 70) // the print's first frame, before job.started
	l.Started(coreOne, "job-1", "", at(69))
	odo(l, coreOne, 2000, 80)
	got := settle(t, l, coreOne, "job-1", "finished", 90)
	if len(got) != 1 || got[0].LengthMM != 900 {
		t.Fatalf("bookings = %+v, want 360+540 = 900 mm", got)
	}
	if len(l.tool(coreOne, "0").Loose) != 0 {
		t.Fatalf("loose extrusion older than a minute was kept: %+v", l.tool(coreOne, "0").Loose)
	}
}

// The printer was PRINTING a second before Connect wrote the print's row, and
// the first two odometer frames fell in that second.
func TestExtrusionSinceThePrinterWentBusyIsClaimed(t *testing.T) {
	l := New()
	load(l, coreOne, petg, 0)
	l.Apply(coreOne, "/state", raw("IDLE"), at(0))
	odo(l, coreOne, 80794, 0)
	odo(l, coreOne, 80900, 10) // purge while idle: not the print's
	l.Apply(coreOne, "/state", raw("PRINTING"), at(23))
	odo(l, coreOne, 81154, 23)
	odo(l, coreOne, 81514, 24)
	l.Started(coreOne, "job-1", "", at(25))
	odo(l, coreOne, 92314, 50)
	got := settle(t, l, coreOne, "job-1", "finished", 52)
	if len(got) != 1 || got[0].LengthMM != 11414 {
		t.Fatalf("bookings = %+v, want 92314-80900 = 11414 mm", got)
	}
}
