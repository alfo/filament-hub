package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alfo/filament-hub/internal/ledger"
	"github.com/alfo/filament-hub/internal/spoolman"
	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/stateapi"
)

const (
	coreOne = "00000000-0000-4000-8000-00000000c001"
	h2d     = "00000000-0000-4000-8000-00000000b001"
	petg    = "7f3c2a10-0b6e-4c1d-9a55-3e2f1d0c8b77"
)

// --- fakes -------------------------------------------------------------

type memRecords struct {
	mu   sync.Mutex
	data map[stateapi.Key][]byte
}

func newRecords() *memRecords { return &memRecords{data: map[stateapi.Key][]byte{}} }

func (m *memRecords) Get(_ context.Context, k stateapi.Key) (stateapi.Value, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[k]
	if !ok {
		return stateapi.Value{}, stateapi.ErrNoRecord
	}

	return stateapi.Value{Bytes: append([]byte(nil), v...), Version: 1}, nil
}

func (m *memRecords) Put(_ context.Context, k stateapi.Key, v []byte) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(v) > 64<<10 {
		return 0, stateapi.ErrValueTooLarge
	}
	m.data[k] = append([]byte(nil), v...)

	return 1, nil
}

func (m *memRecords) Delete(_ context.Context, k stateapi.Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, k)

	return nil
}

func (m *memRecords) List(_ context.Context, prefix stateapi.Key) ([]stateapi.Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []stateapi.Key
	for k := range m.data {
		if strings.HasPrefix(string(k), string(prefix)) {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a] < out[b] })

	return out, nil
}

type fakeFleet struct {
	mu      sync.Mutex
	devices map[string]deviceapi.Device
	jobs    map[string]deviceapi.Jobs
}

func (f *fakeFleet) List(context.Context, deviceapi.ListParams) (deviceapi.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var p deviceapi.Page
	for _, d := range f.devices {
		p.Items = append(p.Items, d)
	}

	return p, nil
}

func (f *fakeFleet) Get(_ context.Context, p deviceapi.GetParams) (deviceapi.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.devices[p.ID]
	if !ok {
		return deviceapi.Device{}, deviceapi.ErrNoDevice
	}

	return d, nil
}

func (f *fakeFleet) Jobs(_ context.Context, p deviceapi.JobsParams) (deviceapi.Jobs, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.jobs[p.ID], nil
}

func (f *fakeFleet) set(id, path string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.devices[id]
	if d.State == nil {
		d.State = map[string]json.RawMessage{}
	}
	b, _ := json.Marshal(v)
	d.State[path] = b
	f.devices[id] = d
}

type use struct {
	spool int
	mm, g float64
}

type fakeSpools struct {
	mu     sync.Mutex
	spools map[int]*spoolman.Spool
	uses   []use
	down   bool
	now    func() time.Time
}

func (f *fakeSpools) err() error {
	if f.down {
		return errors.New("connection refused")
	}

	return nil
}

func (f *fakeSpools) Spools(context.Context) ([]spoolman.Spool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return nil, err
	}
	var out []spoolman.Spool
	for _, s := range f.spools {
		out = append(out, *s)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })

	return out, nil
}

func (f *fakeSpools) ByTag(_ context.Context, uid string) (spoolman.Spool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return spoolman.Spool{}, err
	}
	for _, s := range f.spools {
		for _, t := range s.Tags {
			if normalUID(t.UID) == normalUID(uid) {
				return *s, nil
			}
		}
	}

	return spoolman.Spool{}, spoolman.ErrNotFound
}

func (f *fakeSpools) Get(_ context.Context, id int) (spoolman.Spool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return spoolman.Spool{}, err
	}
	s, ok := f.spools[id]
	if !ok {
		return spoolman.Spool{}, spoolman.ErrNotFound
	}

	return *s, nil
}

func (f *fakeSpools) book(id int, mm, g float64) (spoolman.Spool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return spoolman.Spool{}, err
	}
	s, ok := f.spools[id]
	if !ok {
		return spoolman.Spool{}, spoolman.ErrNotFound
	}
	f.uses = append(f.uses, use{id, mm, g})
	s.UsedWeight += g + mm*0.003054 // PETG, 1.75 mm
	t := f.now()
	s.LastUsed = &t

	return *s, nil
}

func (f *fakeSpools) UseLength(_ context.Context, id int, mm float64) (spoolman.Spool, error) {
	return f.book(id, mm, 0)
}

func (f *fakeSpools) UseWeight(_ context.Context, id int, g float64) (spoolman.Spool, error) {
	return f.book(id, 0, g)
}

func (f *fakeSpools) Update(_ context.Context, id int, ch spoolman.Change) (spoolman.Spool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return spoolman.Spool{}, err
	}
	s, ok := f.spools[id]
	if !ok {
		return spoolman.Spool{}, spoolman.ErrNotFound
	}
	if ch.Location != nil {
		s.Location = *ch.Location
	}
	if ch.Archived != nil {
		s.Archived = *ch.Archived
	}
	if ch.RemainingWeight != nil {
		left := *ch.RemainingWeight
		s.RemainingWeight = &left
		s.UsedWeight = s.FullWeight() - left
	}

	return *s, nil
}

// --- rig ---------------------------------------------------------------

type rig struct {
	t     *testing.T
	now   time.Time
	rec   *memRecords
	fleet *fakeFleet
	sm    *fakeSpools
	acc   *fakeAccess
	hub   *Hub
	seq   int
	// who is the person the test's requests come from.
	who string
}

func settings() Settings {
	return Settings{
		SpoolmanURL: "http://spoolman.test", BambuMode: ModeShadow, PrusaMode: ModeBook,
		OpenTagField: "opentag_instance_uuid", BambuUUIDField: "tag",
	}
}

func newRig(t *testing.T, set Settings) *rig {
	r := &rig{
		t:     t,
		now:   time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC),
		rec:   newRecords(),
		fleet: &fakeFleet{devices: map[string]deviceapi.Device{}, jobs: map[string]deviceapi.Jobs{}},
	}
	weight := 1000.0
	r.sm = &fakeSpools{now: func() time.Time { return r.now }, spools: map[int]*spoolman.Spool{
		7: {ID: 7, Filament: spoolman.Filament{Name: "PETG Galaxy Black", Material: "PETG", Vendor: &spoolman.Vendor{Name: "Prusament"}},
			InitialWeight: &weight, Extra: map[string]string{"opentag_instance_uuid": `"` + petg + `"`}},
		9: {ID: 9, Filament: spoolman.Filament{Name: "PLA Basic Black", Material: "PLA", Vendor: &spoolman.Vendor{Name: "Bambu Lab"}},
			InitialWeight: &weight, Tags: []spoolman.Tag{{UID: "A1:B2:C3:D4:E5:F6:07:08"}}},
	}}
	r.fleet.devices[coreOne] = deviceapi.Device{ID: coreOne, Name: "Core One", Driver: "xbuddy", Connected: true}
	r.fleet.devices[h2d] = deviceapi.Device{ID: h2d, Name: "H2D", Driver: "bambu", Connected: true}
	r.acc = &fakeAccess{allowAll: true}
	r.who = "user:tester"
	r.hub = r.start(set)

	return r
}

func (r *rig) start(set Settings) *Hub {
	h := New(r.rec, r.fleet, r.sm, r.acc, set, nil)
	h.SetClock(func() time.Time { return r.now })
	if err := h.Load(context.Background()); err != nil {
		r.t.Fatal(err)
	}

	return h
}

func (r *rig) advance(d time.Duration) { r.now = r.now.Add(d) }

func (r *rig) envelope(typ, device string, data any) json.RawMessage {
	r.seq++
	b, _ := json.Marshal(map[string]any{
		"specversion": "1.0", "id": fmt.Sprint(r.seq), "type": typ, "time": r.now,
		"source": "urn:prusa:site:local/device/" + device, "subject": "device:" + device, "data": data,
	})

	return b
}

func (r *rig) window(w busapi.Window) {
	r.t.Helper()
	r.seq++
	w.Cursor = fmt.Sprintf("cursor-%d", r.seq)
	err := r.hub.HandleWindow(context.Background(), w)
	if w.Resync && errors.Is(err, ErrResync) {
		if r.hub.Cursor() != "" {
			r.t.Fatalf("the cursor was kept across a resync")
		}

		return
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) sample(device, path string, v any) {
	r.fleet.set(device, path, v)
	r.window(busapi.Window{Telemetry: []json.RawMessage{r.envelope(TypeTelemetry, device, map[string]any{"path": path, "value": v})}})
}

func (r *rig) started(device, job string) {
	r.window(busapi.Window{Events: []json.RawMessage{r.envelope(TypeJobStarted, device, map[string]any{
		"job_id": job, "path": "/usb/cube.bgcode", "display_name": "cube.bgcode", "started": r.now,
	})}})
}

func (r *rig) settled(device, job, outcome string) {
	r.window(busapi.Window{Events: []json.RawMessage{r.envelope(TypeJobSettled, device, map[string]any{
		"job_id": job, "display_name": "cube.bgcode", "started": r.now.Add(-time.Hour), "ended": r.now, "outcome": outcome,
	})}})
}

func (r *rig) tick() {
	r.hub.Tick(context.Background())
}

func (r *rig) settle() {
	r.advance(11 * time.Second)
	r.tick()
}

func (r *rig) only(state string) ledger.Booking {
	r.t.Helper()
	list := r.hub.Bookings(0)
	if len(list) != 1 {
		r.t.Fatalf("bookings = %+v, want one", list)
	}
	if list[0].State != state {
		r.t.Fatalf("booking is %s (%s), want %s", list[0].State, list[0].Note, state)
	}

	return list[0]
}

// --- tests ---------------------------------------------------------------

func TestCubeIsBookedOnItsSpool(t *testing.T) {
	r := newRig(t, settings())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(coreOne, "/tools/0/odometer_e", 154)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/state", "PAUSED") // heating, firmware 8.0.0
	for _, mm := range []float64{300, 900, 1383} {
		r.advance(time.Second)
		r.sample(coreOne, "/tools/0/odometer_e", mm)
	}
	r.settled(coreOne, "job-1", "finished")
	r.tick()
	if len(r.sm.uses) != 0 {
		t.Fatalf("booked before the grace period: %v", r.sm.uses)
	}
	r.settle()

	b := r.only(ledger.StateSent)
	if b.SpoolID != 7 || b.LengthMM != 1229 {
		t.Fatalf("booking = %+v", b)
	}
	if len(r.sm.uses) != 1 || r.sm.uses[0] != (use{7, 1229, 0}) {
		t.Fatalf("uses = %v, want 1229 mm on spool 7 once", r.sm.uses)
	}
	r.settle()
	if len(r.sm.uses) != 1 {
		t.Fatalf("booked twice: %v", r.sm.uses)
	}
}

// The final odometer reading is only in the state tree, not in any frame
// the hub saw: the read at finalize still counts it.
func TestFinalReadCountsTheLastExtrusion(t *testing.T) {
	r := newRig(t, settings())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(coreOne, "/tools/0/odometer_e", 100)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 500)
	r.fleet.set(coreOne, "/tools/0/odometer_e", 620)
	r.settled(coreOne, "job-1", "finished")
	r.settle()
	if b := r.only(ledger.StateSent); b.LengthMM != 520 {
		t.Fatalf("booked %v mm, want 520", b.LengthMM)
	}
}

func TestPrusaShadowModeBooksNothing(t *testing.T) {
	set := settings()
	set.PrusaMode = ModeShadow
	r := newRig(t, set)
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(coreOne, "/tools/0/odometer_e", 0)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 50)
	r.settled(coreOne, "job-1", "finished")
	r.settle()
	b := r.only(ledger.StateShadow)
	if b.SpoolID != 7 || len(r.sm.uses) != 0 {
		t.Fatalf("booking = %+v, uses = %v", b, r.sm.uses)
	}
}

func bambuPrint(r *rig) {
	r.hub.Reconcile(context.Background())
	r.sample(h2d, "/tools/0.0.1/material_package_instance/actual_netto_full_weight", 1000)
	r.sample(h2d, "/bambu/trays/0.0.1/tag_uid", "A1B2C3D4E5F60708")
	r.sample(h2d, "/bambu/trays/0.0.1/remain_percent", 80)
	r.started(h2d, "job-b")
	r.advance(time.Minute)
	r.sample(h2d, "/bambu/trays/0.0.1/remain_percent", 77)
	r.settled(h2d, "job-b", "finished")
	r.settle()
}

// With bambu_mode shadow (another tool books the Bambu printer), the hub only counts it.
func TestBambuIsShadowByDefault(t *testing.T) {
	r := newRig(t, settings())
	bambuPrint(r)
	b := r.only(ledger.StateShadow)
	if b.SpoolID != 9 || b.WeightG != 30 || len(r.sm.uses) != 0 {
		t.Fatalf("booking = %+v, uses = %v", b, r.sm.uses)
	}
}

func TestBambuBookModeBooksGrams(t *testing.T) {
	set := settings()
	set.BambuMode = ModeBook
	r := newRig(t, set)
	bambuPrint(r)
	r.only(ledger.StateSent)
	if len(r.sm.uses) != 1 || r.sm.uses[0] != (use{9, 0, 30}) {
		t.Fatalf("uses = %v, want 30 g on spool 9", r.sm.uses)
	}
}

func TestUnmatchedIsBookedOnceAPersonPicksASpool(t *testing.T) {
	r := newRig(t, settings())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", "not-in-spoolman")
	r.sample(coreOne, "/tools/0/odometer_e", 0)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 400)
	r.settled(coreOne, "job-1", "finished")
	r.settle()
	b := r.only(ledger.StateUnmatched)
	if len(r.sm.uses) != 0 {
		t.Fatalf("an unmatched print was booked: %v", r.sm.uses)
	}

	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	res, err := http.Post(srv.URL+"/bookings/"+b.ID+"/assign", "application/json", strings.NewReader(`{"spool_id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("assign answered %s", res.Status)
	}
	if b := r.only(ledger.StateSent); b.SpoolID != 7 || len(r.sm.uses) != 1 || r.sm.uses[0].mm != 400 {
		t.Fatalf("booking = %+v, uses = %v", b, r.sm.uses)
	}
	// A second pick is refused: it is booked.
	res, _ = http.Post(srv.URL+"/bookings/"+b.ID+"/assign", "application/json", strings.NewReader(`{"spool_id":7}`))
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("second assign answered %s", res.Status)
	}
}

func TestUnmatchedIsBookedWhenTheTagTurnsUp(t *testing.T) {
	r := newRig(t, settings())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", "late-tag")
	r.sample(coreOne, "/tools/0/odometer_e", 0)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 10)
	r.settled(coreOne, "job-1", "finished")
	r.settle()
	r.only(ledger.StateUnmatched)

	r.sm.spools[7].Extra["opentag_instance_uuid"] = `"late-tag"`
	r.advance(11 * time.Minute)
	r.tick()
	r.only(ledger.StateSent)
}

func TestSpoolmanDownKeepsTheBookingPending(t *testing.T) {
	r := newRig(t, settings())
	r.sm.down = true
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(coreOne, "/tools/0/odometer_e", 0)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 77)
	r.settled(coreOne, "job-1", "finished")
	r.settle()
	r.only(ledger.StatePending)

	r.sm.down = false
	r.advance(time.Minute)
	r.tick()
	r.only(ledger.StateSent)
	if len(r.sm.uses) != 1 {
		t.Fatalf("uses = %v", r.sm.uses)
	}
}

// The hub stopped between handing a booking to Spoolman and hearing back.
func TestRestartMidSendDoesNotBookTwice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wentIn    bool
		wantCalls int
	}{{"it went in", true, 0}, {"it did not", false, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, settings())
			tried := r.now
			b := ledger.Booking{ID: "job-x-0", JobID: "job-x", Device: coreOne, Key: "opentag:" + petg,
				LengthMM: 100, State: ledger.StateSending, Created: tried, Tried: tried}
			raw, _ := json.Marshal(b)
			r.rec.Put(context.Background(), "booking/job-x-0", raw)
			if tc.wentIn {
				at := tried.Add(time.Second)
				r.sm.spools[7].LastUsed = &at
			}
			r.advance(5 * time.Second)
			r.hub = r.start(settings())
			r.tick()
			r.only(ledger.StateSent)
			if len(r.sm.uses) != tc.wantCalls {
				t.Fatalf("uses = %v, want %d", r.sm.uses, tc.wantCalls)
			}
		})
	}
}

// The hub restarts mid-print; Connect does not send job.started again.
func TestHubRestartMidPrint(t *testing.T) {
	r := newRig(t, settings())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(coreOne, "/tools/0/odometer_e", 154)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 600)
	r.advance(time.Minute) // past the save throttle
	r.tick()

	r.hub = r.start(settings())
	if got := r.hub.Cursor(); got == "" {
		t.Fatalf("the cursor was not kept")
	}
	r.fleet.jobs[coreOne] = deviceapi.Jobs{Current: &deviceapi.Job{ID: "job-1", Started: r.now.Add(-time.Minute)}}
	r.hub.Reconcile(context.Background())
	r.sample(coreOne, "/tools/0/odometer_e", 1383)
	r.settled(coreOne, "job-1", "finished")
	r.settle()
	if b := r.only(ledger.StateSent); b.LengthMM != 1229 {
		t.Fatalf("booked %v mm, want 1229", b.LengthMM)
	}
}

// The stream could not be resumed and the end of the print fell in the gap:
// the reconcile reads it from Connect's job row.
func TestResyncSettlesAPrintThatEndedInTheGap(t *testing.T) {
	r := newRig(t, settings())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(coreOne, "/tools/0/odometer_e", 0)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 200)

	ended := r.now.Add(time.Minute)
	r.fleet.set(coreOne, "/tools/0/odometer_e", 350)
	r.fleet.jobs[coreOne] = deviceapi.Jobs{Last: &deviceapi.Job{ID: "job-1", Ended: &ended, Outcome: "cancelled"}}
	r.advance(2 * time.Minute)
	r.window(busapi.Window{Resync: true})
	r.tick() // the re-read happens on the tick, not in the stream callback
	r.settle()
	b := r.only(ledger.StateSent)
	if b.LengthMM != 350 || b.Outcome != "cancelled" {
		t.Fatalf("booking = %+v, want 350 mm cancelled", b)
	}
}

// H2D off at its plug: Connect keeps the last state, the print stays
// open, nothing is raised, and it settles when the printer comes back.
func TestPrinterOffAtThePlugIsNotAFault(t *testing.T) {
	set := settings()
	set.BambuMode = ModeBook
	r := newRig(t, set)
	r.hub.Reconcile(context.Background())
	r.sample(h2d, "/tools/0.0.1/material_package_instance/actual_netto_full_weight", 1000)
	r.sample(h2d, "/bambu/trays/0.0.1/tag_uid", "A1B2C3D4E5F60708")
	r.sample(h2d, "/bambu/trays/0.0.1/remain_percent", 50)
	r.started(h2d, "job-b")

	d := r.fleet.devices[h2d]
	d.Connected = false
	r.fleet.devices[h2d] = d
	r.advance(6 * time.Hour)
	r.tick()
	if len(r.hub.Bookings(0)) != 0 || len(r.hub.led.Open()) != 1 {
		t.Fatalf("an unreachable printer changed something")
	}

	d.Connected = true
	r.fleet.devices[h2d] = d
	r.sample(h2d, "/bambu/trays/0.0.1/remain_percent", 49)
	r.settled(h2d, "job-b", "unknown")
	r.settle()
	if b := r.only(ledger.StateSent); b.WeightG != 10 || b.Outcome != "unknown" {
		t.Fatalf("booking = %+v", b)
	}
}

func TestStatusShowsTheLoadedSpool(t *testing.T) {
	r := newRig(t, settings())
	r.hub.Reconcile(context.Background())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	rem := 742.0
	r.sm.spools[7].RemainingWeight = &rem

	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/devices/" + coreOne + "/line")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]string
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body["line"] != "Prusament PETG Galaxy Black · 742 g" {
		t.Fatalf("line = %q", body["line"])
	}
}

func TestSettingsRefuseAnUnknownMode(t *testing.T) {
	set := settings()
	set.BambuMode = "maybe"
	if set.Validate() == nil {
		t.Fatal("bambu_mode maybe was accepted")
	}
}

func TestSpoolsListSaysWhereEachIsLoaded(t *testing.T) {
	r := newRig(t, settings())
	r.hub.Reconcile(context.Background())
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", petg)
	r.sample(h2d, "/bambu/trays/0.0.1/tag_uid", "A1B2C3D4E5F60708")

	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/spools")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body struct {
		Spools []SpoolView `json:"spools"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	got := map[int]string{}
	for _, s := range body.Spools {
		got[s.ID] = s.LoadedOn
		if !s.Tagged {
			t.Fatalf("spool %d is matched by a tag but reads untagged", s.ID)
		}
	}
	if got[7] != "Core One" || got[9] != "H2D, tray 0.0.1" || len(got) != 2 {
		t.Fatalf("loaded on = %v", got)
	}
}

func TestSpoolEditsGoToSpoolman(t *testing.T) {
	r := newRig(t, settings())
	r.hub.Reconcile(context.Background())
	srv := httptest.NewServer(r.routes())
	defer srv.Close()

	patch := func(id, body string) (int, SpoolView) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/spools/"+id, strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var v SpoolView
		_ = json.NewDecoder(res.Body).Decode(&v)

		return res.StatusCode, v
	}

	if code, v := patch("7", `{"location":"  Dry box  ","remaining_g":412.5}`); code != http.StatusOK ||
		v.Location != "Dry box" || v.Remaining == nil || *v.Remaining != 412.5 {
		t.Fatalf("edit: %d %+v", code, v)
	}
	if s := r.sm.spools[7]; s.Location != "Dry box" || *s.RemainingWeight != 412.5 {
		t.Fatalf("spoolman has %+v", s)
	}
	if code, _ := patch("7", `{"archived":true}`); code != http.StatusOK || !r.sm.spools[7].Archived {
		t.Fatalf("archive: %d", code)
	}
	for _, c := range []struct {
		id, body string
		want     int
	}{
		{"7", `{}`, http.StatusBadRequest},
		{"7", `{"remaining_g":-1}`, http.StatusBadRequest},
		{"7", `not json`, http.StatusBadRequest},
		{"404", `{"archived":true}`, http.StatusNotFound},
		{"x", `{"archived":true}`, http.StatusNotFound},
	} {
		if code, _ := patch(c.id, c.body); code != c.want {
			t.Errorf("PATCH /spools/%s %s = %d, want %d", c.id, c.body, code, c.want)
		}
	}
}

// fakeAccess answers access.check from a table of person, action and device.
type fakeAccess struct {
	mu       sync.Mutex
	allowAll bool
	grants   map[string]bool // "person action device"
	err      error
	asked    int
}

func (f *fakeAccess) Check(_ context.Context, p accessapi.CheckParams) (accessapi.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.err != nil {
		return accessapi.Decision{}, f.err
	}
	if p.ObjectType != "device" {
		return accessapi.Decision{}, nil
	}

	return accessapi.Decision{Allowed: f.allowAll || f.grants[p.Subject+" "+p.Action+" "+p.ObjectID]}, nil
}

// grant lets person take each action on device, and nothing else.
func (f *fakeAccess) grant(person, device string, actions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowAll = false
	if f.grants == nil {
		f.grants = map[string]bool{}
	}
	for _, a := range actions {
		f.grants[person+" "+a+" "+device] = true
	}
}

// routes serves the hub's routes as the host does: each request carries the
// principal it authorized, on the context routesapi.PrincipalOf reads.
func (r *rig) routes() http.Handler {
	inner := r.hub.Routes()

	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body := []byte{}
		if req.Body != nil {
			var buf strings.Builder
			_, _ = io.Copy(&buf, req.Body)
			body = []byte(buf.String())
		}
		hosted, err := routesapi.Request{
			Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery,
			Headers: req.Header, Body: body, Principal: r.who,
		}.HTTP(req.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)

			return
		}
		inner.ServeHTTP(w, hosted)
	})
}

func (r *rig) get(srv *httptest.Server, path string, into any) int {
	r.t.Helper()
	res, err := http.Get(srv.URL + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	if into != nil {
		if err := json.NewDecoder(res.Body).Decode(into); err != nil {
			r.t.Fatal(err)
		}
	}

	return res.StatusCode
}

// unmatchedPrint leaves one booking on the Core One that waits for a spool.
func (r *rig) unmatchedPrint() ledger.Booking {
	r.t.Helper()
	r.sample(coreOne, "/tools/0/material_package_instance/uuid", "not-in-spoolman")
	r.sample(coreOne, "/tools/0/odometer_e", 0)
	r.started(coreOne, "job-1")
	r.sample(coreOne, "/tools/0/odometer_e", 400)
	r.settled(coreOne, "job-1", "finished")
	r.settle()

	return r.only(ledger.StateUnmatched)
}

func TestRoutesNameOnlyPrintersTheCallerMayObserve(t *testing.T) {
	r := newRig(t, settings())
	r.hub.Reconcile(context.Background())
	r.unmatchedPrint()
	srv := httptest.NewServer(r.routes())
	defer srv.Close()

	// The tester may observe nothing.
	r.acc.grant("user:other", coreOne, actionObserve)
	var st map[string]any
	if r.get(srv, "/status", &st) != http.StatusOK {
		t.Fatal("status refused")
	}
	if st["devices"] != nil || st["open"] != nil || st["waiting"] != float64(0) {
		t.Fatalf("status shows printers the caller may not see: %v", st)
	}
	var bookings struct{ Bookings []ledger.Booking }
	r.get(srv, "/bookings", &bookings)
	if len(bookings.Bookings) != 0 {
		t.Fatalf("bookings of hidden printers: %+v", bookings.Bookings)
	}
	var line map[string]string
	r.get(srv, "/devices/"+coreOne+"/line", &line)
	if line["line"] != "" {
		t.Fatalf("line of a hidden printer: %q", line["line"])
	}
	var spools struct {
		Spools []map[string]any
	}
	r.get(srv, "/spools", &spools)
	for _, s := range spools.Spools {
		if s["loaded_on"] != nil {
			t.Fatalf("a spool names a hidden printer: %v", s)
		}
	}

	// Now the Core One only.
	r.acc.grant(r.who, coreOne, actionObserve)
	r.advance(keepFor)
	var seen Status
	r.get(srv, "/status", &seen)
	if len(seen.Devices) != 1 || seen.Devices[0].ID != coreOne || seen.Waiting != 1 {
		t.Fatalf("status = %+v", seen)
	}
	r.get(srv, "/bookings", &bookings)
	if len(bookings.Bookings) != 1 || bookings.Bookings[0].Device != coreOne {
		t.Fatalf("bookings = %+v", bookings.Bookings)
	}
}

func TestARequestWithNoPrincipalSeesNothing(t *testing.T) {
	r := newRig(t, settings())
	r.hub.Reconcile(context.Background())
	r.who = ""
	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	var st Status
	r.get(srv, "/status", &st)
	if len(st.Devices) != 0 {
		t.Fatalf("status without a principal = %+v", st)
	}
}

func TestAssignNeedsOperateOnThePrinter(t *testing.T) {
	r := newRig(t, settings())
	b := r.unmatchedPrint()
	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	post := func() int {
		res, err := http.Post(srv.URL+"/bookings/"+b.ID+"/assign", "application/json", strings.NewReader(`{"spool_id":7}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()

		return res.StatusCode
	}

	r.acc.grant("user:other", b.Device, actionOperate)
	if got := post(); got != http.StatusNotFound {
		t.Fatalf("a caller who can't see the printer got %d", got)
	}
	r.acc.grant(r.who, b.Device, actionObserve)
	r.advance(keepFor)
	if got := post(); got != http.StatusForbidden {
		t.Fatalf("an observer got %d", got)
	}
	if len(r.sm.uses) != 0 {
		t.Fatal("a refused assign still booked")
	}
	r.acc.grant(r.who, b.Device, actionOperate)
	r.advance(keepFor)
	if got := post(); got != http.StatusOK {
		t.Fatalf("an operator got %d", got)
	}
}

func TestAssignRefusesWhenConnectCannotAnswer(t *testing.T) {
	r := newRig(t, settings())
	b := r.unmatchedPrint()
	r.acc.err = errors.New("host down")
	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	res, err := http.Post(srv.URL+"/bookings/"+b.ID+"/assign", "application/json", strings.NewReader(`{"spool_id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || len(r.sm.uses) != 0 {
		t.Fatalf("assign answered %s with uses %v", res.Status, r.sm.uses)
	}
}

func TestStatusLeavesSpoolmansAddressOut(t *testing.T) {
	set := settings()
	set.SpoolmanURL = "http://admin:s3cret@spoolman.test"
	r := newRig(t, set)
	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var buf strings.Builder
	_, _ = io.Copy(&buf, res.Body)
	if strings.Contains(buf.String(), "s3cret") || strings.Contains(buf.String(), "spoolman.test") {
		t.Fatalf("status carries the address: %s", buf.String())
	}
}

func TestOnlyAnHTTPSpoolmanAddressIsAccepted(t *testing.T) {
	for addr, ok := range map[string]bool{
		"http://spoolman.local:7912": true, "https://spoolman.example": true,
		"file:///etc/passwd": false, "ftp://spoolman.local": false, "spoolman.local:7912": false,
		"http://": false, "unix:///run/spoolman.sock": false,
	} {
		set := settings()
		set.SpoolmanURL = addr
		if err := set.Validate(); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestAnswersAreKeptForAWhile(t *testing.T) {
	r := newRig(t, settings())
	r.hub.Reconcile(context.Background())
	srv := httptest.NewServer(r.routes())
	defer srv.Close()
	r.get(srv, "/status", nil)
	asked := r.acc.asked
	r.get(srv, "/status", nil)
	if r.acc.asked != asked {
		t.Fatalf("asked again within keepFor: %d then %d", asked, r.acc.asked)
	}
	r.advance(keepFor)
	r.get(srv, "/status", nil)
	if r.acc.asked == asked {
		t.Fatal("never asked again after keepFor")
	}
}
