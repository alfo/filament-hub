// Package hub joins Connect's event stream to the ledger and the ledger's
// bookings to Spoolman. It holds no spool list of its own: Spoolman does.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alfo/filament-hub/internal/ledger"
	"github.com/alfo/filament-hub/internal/spoolman"
	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/stateapi"
)

// The event types the hub reads.
const (
	TypeJobStarted = "com.prusa.connect.device.job.started"
	TypeJobSettled = "com.prusa.connect.device.job.settled"
	TypeTelemetry  = "com.prusa.connect.device.telemetry.sampled"
)

// Modes for a printer family.
const (
	ModeBook   = "book"
	ModeShadow = "shadow"
)

// Settings is the module's configuration, as module.yaml declares it.
type Settings struct {
	SpoolmanURL    string `json:"spoolman_url"`
	BambuMode      string `json:"bambu_mode"`
	PrusaMode      string `json:"prusa_mode"`
	OpenTagField   string `json:"opentag_field"`
	BambuUUIDField string `json:"bambu_uuid_field"`
}

// Validate refuses a mode that is neither book nor shadow, and a Spoolman
// address that is not http or https.
func (s Settings) Validate() error {
	for name, mode := range map[string]string{"bambu_mode": s.BambuMode, "prusa_mode": s.PrusaMode} {
		if mode != ModeBook && mode != ModeShadow {
			return fmt.Errorf("%s is %q: it is book or shadow", name, mode)
		}
	}
	if s.SpoolmanURL == "" {
		return errors.New("spoolman_url is empty")
	}
	u, err := url.Parse(s.SpoolmanURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("spoolman_url is an http or https address, such as http://spoolman.local:7912")
	}

	return nil
}

// Records is the part of the host's record store the hub uses.
type Records interface {
	Get(ctx context.Context, key stateapi.Key) (stateapi.Value, error)
	Put(ctx context.Context, key stateapi.Key, value []byte) (uint64, error)
	Delete(ctx context.Context, key stateapi.Key) error
	List(ctx context.Context, prefix stateapi.Key) ([]stateapi.Key, error)
}

// Fleet is the part of the host's device API the hub uses.
type Fleet interface {
	List(ctx context.Context, params deviceapi.ListParams) (deviceapi.Page, error)
	Get(ctx context.Context, params deviceapi.GetParams) (deviceapi.Device, error)
	Jobs(ctx context.Context, params deviceapi.JobsParams) (deviceapi.Jobs, error)
}

// Spools is the part of Spoolman the hub uses.
type Spools interface {
	Spools(ctx context.Context) ([]spoolman.Spool, error)
	ByTag(ctx context.Context, uid string) (spoolman.Spool, error)
	Get(ctx context.Context, id int) (spoolman.Spool, error)
	UseLength(ctx context.Context, id int, mm float64) (spoolman.Spool, error)
	UseWeight(ctx context.Context, id int, g float64) (spoolman.Spool, error)
	Update(ctx context.Context, id int, ch spoolman.Change) (spoolman.Spool, error)
}

const (
	keyState       = stateapi.Key("state")
	prefixBooking  = "booking/"
	saveEvery      = 10 * time.Second
	unmatchedRetry = 10 * time.Minute
	pendingRetry   = 30 * time.Second
	keepBookings   = 90 * 24 * time.Hour
	spoolCacheFor  = time.Minute
)

type stored struct {
	Ledger *ledger.Ledger `json:"ledger"`
	Cursor string         `json:"cursor,omitempty"`
}

// Hub is one running filament hub.
type Hub struct {
	rec    Records
	fleet  Fleet
	sm     Spools
	rights *rights
	set    Settings
	log    io.Writer
	now    func() time.Time

	mu       sync.Mutex
	led      *ledger.Ledger
	cursor   string
	bookings map[string]*ledger.Booking
	dirty    bool
	savedAt  time.Time
	prunedAt time.Time
	inflight map[string]bool
	// resync asks the tick to read every printer again. It is never done
	// from the stream's callback: a call made there waits behind the very
	// stream it is called from.
	resync bool

	spoolMu    sync.Mutex
	spoolCache []spoolman.Spool
	spoolAt    time.Time
	spoolErr   error
}

// New builds a hub. access answers what the person behind a request may do
// with each printer. Call Load before anything else.
func New(rec Records, fleet Fleet, sm Spools, access Access, set Settings, log io.Writer) *Hub {
	h := &Hub{
		rec: rec, fleet: fleet, sm: sm, set: set, log: log, now: time.Now,
		led: ledger.New(), bookings: map[string]*ledger.Booking{}, inflight: map[string]bool{},
	}
	h.rights = newRights(access, func() time.Time { return h.now() })

	return h
}

// SetClock replaces the clock, for tests.
func (h *Hub) SetClock(now func() time.Time) { h.now = now }

func (h *Hub) logf(format string, args ...any) {
	if h.log != nil {
		fmt.Fprintf(h.log, "filament-hub: "+format+"\n", args...)
	}
}

// Load reads the stored state and bookings.
func (h *Hub) Load(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	v, err := h.rec.Get(ctx, keyState)
	switch {
	case errors.Is(err, stateapi.ErrNoRecord):
	case err != nil:
		return fmt.Errorf("read the state: %w", err)
	default:
		var s struct {
			Ledger json.RawMessage `json:"ledger"`
			Cursor string          `json:"cursor"`
		}
		if err := json.Unmarshal(v.Bytes, &s); err != nil {
			return fmt.Errorf("read the state: %w", err)
		}
		led, err := ledger.Load(s.Ledger)
		if err != nil {
			return err
		}
		h.led, h.cursor = led, s.Cursor
	}

	keys, err := h.rec.List(ctx, prefixBooking)
	if err != nil {
		return fmt.Errorf("list the bookings: %w", err)
	}
	for _, k := range keys {
		v, err := h.rec.Get(ctx, k)
		if err != nil {
			continue
		}
		var b ledger.Booking
		if json.Unmarshal(v.Bytes, &b) == nil {
			h.bookings[b.ID] = &b
		}
	}

	return nil
}

// Cursor is where the event stream resumes.
func (h *Hub) Cursor() string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.cursor
}

// Params is the subscription the hub keeps open.
func (h *Hub) Params() busapi.SubscribeParams {
	return busapi.SubscribeParams{
		Types:      []string{TypeJobStarted, TypeJobSettled, TypeTelemetry},
		Resume:     h.Cursor(),
		IntervalMS: 1000,
	}
}

type envelope struct {
	Type    string          `json:"type"`
	Time    time.Time       `json:"time"`
	Subject string          `json:"subject"`
	Source  string          `json:"source"`
	Data    json.RawMessage `json:"data"`
	order   int
}

func (e envelope) device() string {
	if id, ok := strings.CutPrefix(e.Subject, "device:"); ok {
		return id
	}
	if i := strings.LastIndex(e.Source, "/device/"); i >= 0 {
		return e.Source[i+len("/device/"):]
	}

	return ""
}

// HandleWindow applies one window of the event stream, in time order.
func (h *Hub) HandleWindow(ctx context.Context, w busapi.Window) error {
	var all []envelope
	for i, raw := range append(append([]json.RawMessage{}, w.Events...), w.Telemetry...) {
		var e envelope
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		e.order = i
		all = append(all, e)
	}
	sort.SliceStable(all, func(a, b int) bool { return all[a].Time.Before(all[b].Time) })

	h.mu.Lock()
	jobEvent := false
	for _, e := range all {
		jobEvent = h.apply(e) || jobEvent
	}
	if w.Cursor != "" {
		h.cursor = w.Cursor
	}
	h.dirty = true
	h.mu.Unlock()

	if w.Resync {
		// Connect v0.1.0-beta.1 sends nothing more on a stream that lost
		// continuity, so the hub drops the cursor, subscribes again from the
		// head, and reads every printer to cover the gap.
		h.logf("the event stream lost continuity; reading the printers again")
		h.mu.Lock()
		h.resync, h.cursor, h.dirty = true, "", true
		h.mu.Unlock()
		if err := h.save(ctx, true); err != nil {
			return err
		}

		return ErrResync
	}
	if jobEvent {
		return h.save(ctx, true)
	}

	return h.save(ctx, false)
}

// ErrResync ends a subscription that lost continuity, so the caller opens a
// new one from the head.
var ErrResync = errors.New("the event stream lost continuity")

// apply takes one envelope under the lock and reports whether it opened or
// closed a print.
func (h *Hub) apply(e envelope) bool {
	device := e.device()
	if device == "" {
		return false
	}
	switch e.Type {
	case TypeTelemetry:
		var s struct {
			Path  string          `json:"path"`
			Value json.RawMessage `json:"value"`
		}
		if json.Unmarshal(e.Data, &s) == nil {
			h.led.Apply(device, s.Path, s.Value, e.Time)
		}
	case TypeJobStarted:
		var j struct {
			JobID       string    `json:"job_id"`
			DisplayName string    `json:"display_name"`
			Path        string    `json:"path"`
			Started     time.Time `json:"started"`
		}
		if json.Unmarshal(e.Data, &j) == nil && j.JobID != "" {
			h.led.Started(device, j.JobID, nameOf(j.DisplayName, j.Path), j.Started)
			h.logf("print %s started on %s", j.JobID, device)

			return true
		}
	case TypeJobSettled:
		var j struct {
			JobID       string    `json:"job_id"`
			DisplayName string    `json:"display_name"`
			Path        string    `json:"path"`
			Started     time.Time `json:"started"`
			Ended       time.Time `json:"ended"`
			Outcome     string    `json:"outcome"`
		}
		if json.Unmarshal(e.Data, &j) == nil && j.JobID != "" {
			if j.Ended.IsZero() {
				j.Ended = e.Time
			}
			h.led.Settled(device, j.JobID, nameOf(j.DisplayName, j.Path), j.Outcome, j.Started, j.Ended, h.now())
			h.logf("print %s on %s ended: %s", j.JobID, device, j.Outcome)

			return true
		}
	}

	return false
}

func nameOf(display, path string) string {
	if display != "" {
		return display
	}
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}

	return path
}

// Reconcile reads every printer the hub may see: their drivers, their tool
// trees and the print on each bed. It runs at start and after a resync, so a
// print that started or ended while the stream was away is not lost.
func (h *Hub) Reconcile(ctx context.Context) error {
	page, err := h.fleet.List(ctx, deviceapi.ListParams{Limit: 100})
	if err != nil {
		return fmt.Errorf("list the printers: %w", err)
	}
	for _, d := range page.Items {
		h.mu.Lock()
		h.led.SetDevice(d.ID, d.Driver, d.Name)
		h.applyState(d, h.now())
		h.mu.Unlock()

		jobs, err := h.fleet.Jobs(ctx, deviceapi.JobsParams{ID: d.ID})
		if err != nil {
			h.logf("read the prints of %s: %v", d.ID, err)

			continue
		}
		h.mu.Lock()
		h.reconcileJobs(d.ID, jobs)
		h.mu.Unlock()
	}

	return h.save(ctx, true)
}

func (h *Hub) applyState(d deviceapi.Device, at time.Time) {
	paths := make([]string, 0, len(d.State))
	for p := range d.State {
		if p == "/state" || strings.HasPrefix(p, "/tools/") || strings.HasPrefix(p, "/bambu/trays/") {
			paths = append(paths, p)
		}
	}
	// The odometer id before the odometer, and what is loaded before the
	// odometer, so a reading is counted against the right reset and spool.
	sort.Slice(paths, func(a, b int) bool {
		return rank(paths[a]) < rank(paths[b]) || (rank(paths[a]) == rank(paths[b]) && paths[a] < paths[b])
	})
	for _, p := range paths {
		h.led.Apply(d.ID, p, d.State[p], at)
	}
}

func rank(path string) int {
	switch {
	case strings.HasSuffix(path, "/odometer_e"):
		return 2
	case strings.HasSuffix(path, "/odometer_id"):
		return 0
	}

	return 1
}

func (h *Hub) reconcileJobs(device string, jobs deviceapi.Jobs) {
	now := h.now()
	if c := jobs.Current; c != nil && c.Ended == nil {
		h.led.Started(device, c.ID, nameOf(c.DisplayName, c.Path), c.Started)
	}
	for _, j := range h.led.Open() {
		if j.Device != device || j.Ended != nil {
			continue
		}
		if jobs.Current != nil && jobs.Current.ID == j.ID && jobs.Current.Ended == nil {
			continue
		}
		outcome, ended := "unknown", now
		for _, row := range []*deviceapi.Job{jobs.Current, jobs.Last} {
			if row != nil && row.ID == j.ID && row.Ended != nil {
				outcome, ended = row.Outcome, *row.Ended
			}
		}
		h.led.Settled(device, j.ID, j.Name, outcome, j.Started, ended, now)
	}
}

// save writes the state, at once when force is set and otherwise at most
// every few seconds. Losing an unsaved odometer reading loses nothing: the
// next reading after a restart covers it.
func (h *Hub) save(ctx context.Context, force bool) error {
	h.mu.Lock()
	if !h.dirty || (!force && h.now().Sub(h.savedAt) < saveEvery) {
		h.mu.Unlock()

		return nil
	}
	raw, err := json.Marshal(stored{Ledger: h.led, Cursor: h.cursor})
	h.dirty, h.savedAt = false, h.now()
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if _, err := h.rec.Put(ctx, keyState, raw); err != nil {
		h.mu.Lock()
		h.dirty = true
		h.mu.Unlock()

		return fmt.Errorf("save the state: %w", err)
	}

	return nil
}

func (h *Hub) putBooking(ctx context.Context, b *ledger.Booking) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = h.rec.Put(ctx, stateapi.Key(prefixBooking+b.ID), raw)

	return err
}

// Tick books what is due: prints whose grace period is over, and bookings
// waiting for Spoolman.
func (h *Hub) Tick(ctx context.Context) {
	h.mu.Lock()
	resync := h.resync
	h.resync = false
	h.mu.Unlock()
	if resync {
		if err := h.Reconcile(ctx); err != nil {
			h.logf("reconcile: %v", err)
			h.mu.Lock()
			h.resync = true
			h.mu.Unlock()
		}
	}
	h.finalizeDue(ctx)
	h.sendBookings(ctx)
	h.prune(ctx)
	if err := h.save(ctx, false); err != nil {
		h.logf("%v", err)
	}
}

func (h *Hub) finalizeDue(ctx context.Context) {
	h.mu.Lock()
	due := h.led.Due(h.now())
	h.mu.Unlock()

	for _, j := range due {
		// One last read of the printer, so the final odometer or remain %
		// counts even if no frame carried it.
		if d, err := h.fleet.Get(ctx, deviceapi.GetParams{ID: j.Device}); err == nil {
			// Stamped at the end of the grace period, so it counts
			// towards this print.
			h.mu.Lock()
			h.applyState(d, *j.FinalizeAt)
			h.mu.Unlock()
		} else {
			h.logf("read %s before booking print %s: %v", j.Device, j.ID, err)
		}

		h.mu.Lock()
		bambu := h.led.IsBambu(j.Device)
		mode := h.set.PrusaMode
		if bambu {
			mode = h.set.BambuMode
		}
		made := h.led.Finalize(j.ID, h.now())
		var keep []*ledger.Booking
		for i := range made {
			b := made[i]
			if mode == ModeShadow && b.State == ledger.StatePending {
				b.State = ledger.StateShadow
			}
			h.bookings[b.ID] = &b
			keep = append(keep, &b)
		}
		h.dirty = true
		h.mu.Unlock()

		for _, b := range keep {
			if err := h.putBooking(ctx, b); err != nil {
				h.logf("store booking %s: %v", b.ID, err)
			}
			h.logf("print %s: %s %s %s", b.JobID, b.State, amount(b), b.Key)
		}
		// The bookings are stored before the state that no longer holds the
		// print, so a crash between the two books nothing twice: the print is
		// finalized again and its bookings (same ids) are written over.
		if err := h.save(ctx, true); err != nil {
			h.logf("%v", err)
		}
	}
}

func amount(b *ledger.Booking) string {
	switch {
	case b.LengthMM > 0:
		return fmt.Sprintf("%.1f mm", b.LengthMM)
	case b.WeightG > 0:
		return fmt.Sprintf("%.1f g", b.WeightG)
	case b.Percent > 0:
		return fmt.Sprintf("%.0f%%", b.Percent)
	}

	return "nothing"
}

// sendBookings sends what is waiting. Spoolman is called without the lock.
func (h *Hub) sendBookings(ctx context.Context) {
	now := h.now()
	h.mu.Lock()
	var work []ledger.Booking
	for _, b := range h.bookings {
		switch b.State {
		case ledger.StatePending, ledger.StateSending:
			if b.Tried.IsZero() || now.Sub(b.Tried) >= pendingRetry || b.State == ledger.StateSending {
				work = append(work, *b)
			}
		case ledger.StateUnmatched, ledger.StateShadow:
			if b.SpoolID == 0 && (b.Key != "" || b.State == ledger.StateShadow) && now.Sub(b.Tried) >= unmatchedRetry {
				work = append(work, *b)
			}
		}
	}
	h.mu.Unlock()
	sort.Slice(work, func(a, b int) bool { return work[a].Created.Before(work[b].Created) })

	for _, b := range work {
		h.send(ctx, b)
	}
}

func (h *Hub) send(ctx context.Context, b ledger.Booking) {
	// One sender per booking: the tick and a person's pick never race.
	h.mu.Lock()
	if h.inflight[b.ID] {
		h.mu.Unlock()

		return
	}
	h.inflight[b.ID] = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.inflight, b.ID)
		h.mu.Unlock()
	}()

	now := h.now()
	update := func(b ledger.Booking) {
		h.mu.Lock()
		h.bookings[b.ID] = &b
		h.mu.Unlock()
		if err := h.putBooking(ctx, &b); err != nil {
			h.logf("store booking %s: %v", b.ID, err)
		}
	}

	spool, err := h.resolve(ctx, b)
	if err != nil {
		if errors.Is(err, spoolman.ErrNotFound) {
			if b.State != ledger.StateShadow {
				b.State = ledger.StateUnmatched
			}
			b.Note, b.Tried = "no spool in Spoolman has this tag", now
		} else {
			b.Note, b.Tried = "Spoolman: "+err.Error(), now
		}
		update(b)

		return
	}
	b.SpoolID = spool.ID

	if b.State == ledger.StateShadow {
		b.Note, b.Tried = "counted, not booked: "+spool.Label(), now
		update(b)

		return
	}
	if b.State == ledger.StateUnmatched {
		b.State = ledger.StatePending // the tag has turned up in Spoolman
	}

	// A booking found mid-send after a restart: Spoolman stamps last_used on
	// every use, so a stamp since the attempt means it went through.
	if b.State == ledger.StateSending && spool.LastUsed != nil && !spool.LastUsed.Before(b.Tried) {
		b.State, b.Note = ledger.StateSent, "booked (confirmed after a restart): "+spool.Label()
		update(b)

		return
	}

	grams := b.WeightG
	if b.LengthMM == 0 && grams == 0 && b.Percent > 0 {
		if full := spool.FullWeight(); full > 0 {
			grams = b.Percent / 100 * full
		} else {
			b.State, b.Note, b.Tried = ledger.StateUnmatched, "Spoolman has no full weight for "+spool.Label(), now
			update(b)

			return
		}
	}

	b.State, b.Tried = ledger.StateSending, now
	update(b)

	var after spoolman.Spool
	if b.LengthMM > 0 {
		after, err = h.sm.UseLength(ctx, spool.ID, b.LengthMM)
	} else {
		after, err = h.sm.UseWeight(ctx, spool.ID, grams)
	}
	if err != nil {
		b.State, b.Note = ledger.StatePending, "Spoolman: "+err.Error()
		update(b)
		h.logf("book %s: %v", b.ID, err)

		return
	}
	b.State = ledger.StateSent
	b.Note = fmt.Sprintf("booked on %s (%.1f g used in all)", spool.Label(), after.UsedWeight)
	if b.LengthMM == 0 {
		b.WeightG = grams
	}
	update(b)
	h.invalidateSpools()
	h.logf("booked %s on spool %d (%s)", amount(&b), spool.ID, spool.Label())
}

// resolve finds the spool a booking belongs to.
func (h *Hub) resolve(ctx context.Context, b ledger.Booking) (spoolman.Spool, error) {
	if b.SpoolID != 0 {
		return h.sm.Get(ctx, b.SpoolID)
	}
	kind, value, ok := strings.Cut(b.Key, ":")
	if !ok || value == "" {
		return spoolman.Spool{}, spoolman.ErrNotFound
	}
	switch kind {
	case ledger.KindTag:
		return h.sm.ByTag(ctx, value)
	case ledger.KindOpenTag:
		return h.byExtra(ctx, h.set.OpenTagField, value)
	case ledger.KindBambuUUID:
		return h.byExtra(ctx, h.set.BambuUUIDField, value)
	}

	return spoolman.Spool{}, spoolman.ErrNotFound
}

func (h *Hub) byExtra(ctx context.Context, field, value string) (spoolman.Spool, error) {
	for attempt := range 2 {
		spools, err := h.spools(ctx, attempt == 1)
		if err != nil {
			return spoolman.Spool{}, err
		}
		for _, s := range spools {
			if strings.EqualFold(s.ExtraText(field), value) {
				return s, nil
			}
		}
	}

	return spoolman.Spool{}, spoolman.ErrNotFound
}

// spools is Spoolman's spool list, kept for a minute.
func (h *Hub) spools(ctx context.Context, fresh bool) ([]spoolman.Spool, error) {
	h.spoolMu.Lock()
	defer h.spoolMu.Unlock()
	if h.spoolCache != nil && !fresh && h.now().Sub(h.spoolAt) < spoolCacheFor {
		return h.spoolCache, nil
	}
	if fresh && h.spoolCache != nil && h.now().Sub(h.spoolAt) < 5*time.Second {
		return h.spoolCache, nil
	}
	list, err := h.sm.Spools(ctx)
	h.spoolErr = err
	if err != nil {
		return nil, err
	}
	h.spoolCache, h.spoolAt = list, h.now()

	return list, nil
}

func (h *Hub) invalidateSpools() {
	h.spoolMu.Lock()
	h.spoolAt = time.Time{}
	h.spoolMu.Unlock()
}

// prune forgets finished bookings older than 90 days, once an hour.
func (h *Hub) prune(ctx context.Context) {
	now := h.now()
	if now.Sub(h.prunedAt) < time.Hour {
		return
	}
	h.prunedAt = now
	h.mu.Lock()
	var old []string
	for id, b := range h.bookings {
		if (b.State == ledger.StateSent || b.State == ledger.StateShadow) && now.Sub(b.Created) > keepBookings {
			old = append(old, id)
			delete(h.bookings, id)
		}
	}
	h.mu.Unlock()
	for _, id := range old {
		_ = h.rec.Delete(ctx, stateapi.Key(prefixBooking+id))
	}
}

// Assign books a booking that had no spool onto the spool a person picked.
func (h *Hub) Assign(ctx context.Context, id string, spoolID int) (ledger.Booking, error) {
	h.mu.Lock()
	b, ok := h.bookings[id]
	if !ok {
		h.mu.Unlock()

		return ledger.Booking{}, ErrNoBooking
	}
	if b.State != ledger.StateUnmatched {
		state := b.State
		h.mu.Unlock()

		return ledger.Booking{}, fmt.Errorf("%w: it is %s", ErrNotAssignable, state)
	}
	copied := *b
	h.mu.Unlock()

	if _, err := h.sm.Get(ctx, spoolID); err != nil {
		return ledger.Booking{}, fmt.Errorf("spool %d: %w", spoolID, err)
	}
	copied.SpoolID, copied.State, copied.Tried = spoolID, ledger.StatePending, time.Time{}
	copied.Note = "picked by hand"
	h.send(ctx, copied)

	h.mu.Lock()
	defer h.mu.Unlock()

	return *h.bookings[id], nil
}

// BookingDevice names the printer a booking belongs to.
func (h *Hub) BookingDevice(id string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	b, ok := h.bookings[id]
	if !ok {
		return "", false
	}

	return b.Device, true
}

// Errors the routes map onto statuses.
var (
	ErrNoBooking     = errors.New("no such booking")
	ErrNotAssignable = errors.New("only a booking with no spool can be given one")
)

// Bookings lists the bookings, newest first.
func (h *Hub) Bookings(limit int) []ledger.Booking {
	h.mu.Lock()
	out := make([]ledger.Booking, 0, len(h.bookings))
	for _, b := range h.bookings {
		out = append(out, *b)
	}
	h.mu.Unlock()
	sort.Slice(out, func(a, b int) bool {
		if !out[a].Created.Equal(out[b].Created) {
			return out[a].Created.After(out[b].Created)
		}

		return out[a].ID < out[b].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}

	return out
}
