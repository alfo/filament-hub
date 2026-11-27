// Package ledger counts what each print used, from the tool tree Connect
// publishes. It knows nothing of the wire or of Spoolman: it takes samples and
// job frames, and gives back bookings. Everything it holds is one JSON value,
// so the hub stores it as one record and a restart carries on where it was.
package ledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DriverBambu is the driver name Connect reports for a Bambu printer's connector.
const DriverBambu = "bambu"

// Key kinds: how a spool is recognised on a tool.
const (
	// KindOpenTag is an OpenPrintTag instance uuid, read by a Core One.
	KindOpenTag = "opentag"
	// KindTag is an RFID chip uid, read by the Bambu AMS.
	KindTag = "tag"
	// KindBambuUUID is Bambu's tray uuid, which some Bambu-to-Spoolman tools store in a spool extra field.
	KindBambuUUID = "bambu_uuid"
)

// Booking states.
const (
	// StatePending is waiting to be sent to Spoolman.
	StatePending = "pending"
	// StateSending was handed to Spoolman and not yet confirmed.
	StateSending = "sending"
	// StateSent is booked in Spoolman.
	StateSent = "sent"
	// StateUnmatched has no spool in Spoolman yet.
	StateUnmatched = "unmatched"
	// StateShadow was counted and deliberately not booked.
	StateShadow = "shadow"
)

// Tool is one tool of one printer: a Core One's head, or one AMS tray.
type Tool struct {
	Device string `json:"device"`
	ID     string `json:"id"`

	// Odometer: millimetres extruded, as last read, and the reset id it
	// counts under. OdoAt is when it was read.
	Odo    *float64  `json:"odo,omitempty"`
	OdoID  string    `json:"odo_id,omitempty"`
	OdoAt  time.Time `json:"odo_at,omitzero"`
	odoSet bool

	// What is loaded.
	Instance   string   `json:"instance,omitempty"`    // material_package_instance/uuid
	TagUID     string   `json:"tag_uid,omitempty"`     // /bambu/trays/<id>/tag_uid
	Remain     *float64 `json:"remain,omitempty"`      // /bambu/trays/<id>/remain_percent
	FullWeight *float64 `json:"full_weight,omitempty"` // grams of filament when full
	Material   string   `json:"material,omitempty"`    // abbreviation, for the page

	// Loose is extrusion no print has claimed, kept for a minute: a frame
	// can be stamped a moment before Connect's job.started frame.
	Loose []Loose `json:"loose,omitempty"`
}

// Loose is one unclaimed odometer increase.
type Loose struct {
	At  time.Time `json:"at"`
	MM  float64   `json:"mm"`
	Key string    `json:"key,omitempty"`
}

// keepLoose is how long unclaimed extrusion waits for a print to claim it.
const keepLoose = time.Minute

// Job is one print the ledger is following.
type Job struct {
	ID         string             `json:"id"`
	Device     string             `json:"device"`
	Name       string             `json:"name,omitempty"`
	Started    time.Time          `json:"started"`
	Ended      *time.Time         `json:"ended,omitempty"`
	Outcome    string             `json:"outcome,omitempty"`
	FinalizeAt *time.Time         `json:"finalize_at,omitempty"`
	MM         map[string]float64 `json:"mm,omitempty"`
	// Unmatched is millimetres extruded from a tool with no tag loaded.
	Unmatched float64 `json:"unmatched,omitempty"`
}

// Booking is what one print used from one spool.
type Booking struct {
	ID       string     `json:"id"`
	JobID    string     `json:"job_id"`
	Device   string     `json:"device"`
	Tool     string     `json:"tool,omitempty"`
	JobName  string     `json:"job_name,omitempty"`
	Started  time.Time  `json:"started"`
	Ended    *time.Time `json:"ended,omitempty"`
	Outcome  string     `json:"outcome,omitempty"`
	Key      string     `json:"key,omitempty"` // kind:value, empty when no tag was loaded
	LengthMM float64    `json:"length_mm,omitempty"`
	WeightG  float64    `json:"weight_g,omitempty"`
	// Percent is the AMS remain % used, kept for the page and for a weight
	// worked out from Spoolman when the tray reports no full weight.
	Percent float64   `json:"percent,omitempty"`
	State   string    `json:"state"`
	SpoolID int       `json:"spool_id,omitempty"`
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
	Tried   time.Time `json:"tried,omitzero"`
}

// Device is what the ledger knows of one printer.
type Device struct {
	Driver string `json:"driver,omitempty"`
	Name   string `json:"name,omitempty"`
	// Busy is when /state last went to PRINTING or PAUSED from anything
	// else. Connect stamps job.started when it writes the print's row, a
	// moment after the printer began; extrusion since Busy is the print's.
	Busy  time.Time `json:"busy,omitzero"`
	State string    `json:"state,omitempty"`
}

// Ledger is the whole counting state.
type Ledger struct {
	Devices map[string]*Device `json:"devices"`
	Tools   map[string]*Tool   `json:"tools"`
	Jobs    map[string]*Job    `json:"jobs"`
	// Baselines is the AMS remain % last booked per spool key, so Bambu
	// usage telescopes: every whole percent the AMS reports is booked once.
	Baselines map[string]float64 `json:"baselines"`
	// Grace is how long after a print settles samples still count towards
	// it: the last odometer frame can arrive after the job frame.
	Grace time.Duration `json:"-"`
	seq   int
}

// New returns an empty ledger.
func New() *Ledger {
	l := &Ledger{}
	l.init()

	return l
}

func (l *Ledger) init() {
	if l.Devices == nil {
		l.Devices = map[string]*Device{}
	}
	if l.Tools == nil {
		l.Tools = map[string]*Tool{}
	}
	if l.Jobs == nil {
		l.Jobs = map[string]*Job{}
	}
	if l.Baselines == nil {
		l.Baselines = map[string]float64{}
	}
	if l.Grace == 0 {
		l.Grace = 10 * time.Second
	}
}

// Load reads a ledger the hub stored.
func Load(raw []byte) (*Ledger, error) {
	l := &Ledger{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, l); err != nil {
			return nil, fmt.Errorf("ledger: read the stored state: %w", err)
		}
	}
	l.init()
	for _, t := range l.Tools {
		t.odoSet = t.Odo != nil
	}

	return l, nil
}

// Save renders the ledger for the record store.
func (l *Ledger) Save() ([]byte, error) { return json.Marshal(l) }

// SetDevice records a printer's driver and name.
func (l *Ledger) SetDevice(id, driver, name string) {
	d := l.device(id)
	if driver != "" {
		d.Driver = driver
	}
	if name != "" {
		d.Name = name
	}
}

func (l *Ledger) device(id string) *Device {
	d, ok := l.Devices[id]
	if !ok {
		d = &Device{}
		l.Devices[id] = d
	}

	return d
}

// IsBambu reports whether a printer is driven by the Bambu connector.
func (l *Ledger) IsBambu(device string) bool {
	d, ok := l.Devices[device]

	return ok && d.Driver == DriverBambu
}

func (l *Ledger) tool(device, id string) *Tool {
	k := device + "/" + id
	t, ok := l.Tools[k]
	if !ok {
		t = &Tool{Device: device, ID: id}
		l.Tools[k] = t
	}

	return t
}

// ToolsOf lists a printer's tools in id order.
func (l *Ledger) ToolsOf(device string) []*Tool {
	var out []*Tool
	for _, t := range l.Tools {
		if t.Device == device {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out
}

// KeyOf is how a tool's spool is recognised, or "" when nothing tagged is
// loaded. A Bambu tray is known by its chip uid first, then by tray uuid.
func (l *Ledger) KeyOf(t *Tool) string {
	if l.IsBambu(t.Device) {
		switch {
		case t.TagUID != "":
			return KindTag + ":" + t.TagUID
		case t.Instance != "":
			return KindBambuUUID + ":" + t.Instance
		}

		return ""
	}
	if t.Instance != "" {
		return KindOpenTag + ":" + t.Instance
	}

	return ""
}

// Apply takes one state-tree value. Paths the ledger has no use for are
// ignored. A null value removes what the path held.
func (l *Ledger) Apply(device, path string, value json.RawMessage, at time.Time) {
	switch {
	case path == "/state":
		state := strings.Trim(string(value), `"`)
		d := l.device(device)
		if busy(state) && !busy(d.State) {
			d.Busy = at
		}
		d.State = state
	case strings.HasPrefix(path, "/tools/"):
		rest := strings.TrimPrefix(path, "/tools/")
		id, member, ok := strings.Cut(rest, "/")
		if !ok || !validToolID(id) {
			return
		}
		l.applyTool(l.tool(device, id), member, value, at)
	case strings.HasPrefix(path, "/bambu/trays/"):
		rest := strings.TrimPrefix(path, "/bambu/trays/")
		id, member, ok := strings.Cut(rest, "/")
		if !ok || !validToolID(id) {
			return
		}
		l.device(device).Driver = DriverBambu
		l.applyTray(l.tool(device, id), member, value)
	}
}

func busy(state string) bool { return state == "PRINTING" || state == "PAUSED" }

func validToolID(id string) bool {
	if id == "" {
		return false
	}
	for _, part := range strings.Split(id, ".") {
		if _, err := strconv.Atoi(part); err != nil {
			return false
		}
	}

	return true
}

func (l *Ledger) applyTool(t *Tool, member string, value json.RawMessage, at time.Time) {
	switch member {
	case "odometer_e":
		if v, ok := number(value); ok {
			l.odometer(t, v, at)
		}
	case "odometer_id":
		id := strings.Trim(string(value), `"`)
		if t.OdoID != "" && id != t.OdoID {
			// The odometers were reset: the next reading is a new baseline.
			t.Odo, t.odoSet = nil, false
		}
		t.OdoID = id
	case "material_package_instance":
		if isNull(value) {
			t.Instance, t.FullWeight, t.Material = "", nil, ""
		}
	case "material_package_instance/uuid":
		t.Instance = text(value)
	case "material_package_instance/actual_netto_full_weight":
		if v, ok := number(value); ok && v > 0 {
			t.FullWeight = &v
		} else {
			t.FullWeight = nil
		}
	case "material_package_instance/package/material/abbreviation":
		t.Material = text(value)
	}
}

func (l *Ledger) applyTray(t *Tool, member string, value json.RawMessage) {
	switch member {
	case "tag_uid":
		t.TagUID = text(value)
	case "remain_percent":
		if v, ok := number(value); ok && v >= 0 {
			t.Remain = &v
			// The first reading of a spool is where its counting starts.
			if k := l.KeyOf(t); k != "" {
				if _, seen := l.Baselines[k]; !seen {
					l.Baselines[k] = v
				}
			}
		} else {
			t.Remain = nil
		}
	}
}

// odometer adds an increase to the print running on the tool's printer.
func (l *Ledger) odometer(t *Tool, v float64, at time.Time) {
	if !t.odoSet || t.Odo == nil {
		t.Odo, t.OdoAt, t.odoSet = &v, at, true

		return
	}
	delta := v - *t.Odo
	t.Odo, t.OdoAt = &v, at
	if delta <= 0 {
		// Zero is nothing new; below zero is a reset the firmware made
		// without a new odometer id. Either way the new value is the base.
		return
	}
	key := l.KeyOf(t)
	job := l.runningJob(t.Device, at)
	if job == nil {
		kept := t.Loose[:0]
		for _, x := range t.Loose {
			if at.Sub(x.At) <= keepLoose {
				kept = append(kept, x)
			}
		}
		t.Loose = append(kept, Loose{At: at, MM: delta, Key: key})

		return
	}
	job.add(key, delta)
}

func (j *Job) add(key string, mm float64) {
	if key == "" {
		j.Unmatched += mm

		return
	}
	if j.MM == nil {
		j.MM = map[string]float64{}
	}
	j.MM[key] += mm
}

// runningJob is the print an extrusion at this moment belongs to: one still
// running, or failing that one that settled within the grace period.
func (l *Ledger) runningJob(device string, at time.Time) *Job {
	var settling *Job
	for _, j := range l.Jobs {
		if j.Device != device {
			continue
		}
		if j.Ended == nil {
			return j
		}
		if j.FinalizeAt != nil && !at.After(*j.FinalizeAt) {
			settling = j
		}
	}

	return settling
}

// Started opens a print. A second frame for the same print changes nothing.
func (l *Ledger) Started(device, jobID, name string, started time.Time) {
	if _, ok := l.Jobs[jobID]; ok {
		return
	}
	j := &Job{ID: jobID, Device: device, Name: name, Started: started}
	l.Jobs[jobID] = j
	l.claimLoose(j)
}

// claimLoose gives a print the extrusion read on its printer since it began.
func (l *Ledger) claimLoose(j *Job) {
	from := j.Started
	if d, ok := l.Devices[j.Device]; ok && busy(d.State) && d.Busy.Before(from) && from.Sub(d.Busy) <= keepLoose {
		from = d.Busy
	}
	for _, t := range l.ToolsOf(j.Device) {
		kept := t.Loose[:0]
		for _, x := range t.Loose {
			if !x.At.Before(from) {
				j.add(x.Key, x.MM)
			} else if j.Started.Sub(x.At) <= keepLoose {
				kept = append(kept, x)
			}
		}
		t.Loose = kept
		if len(t.Loose) == 0 {
			t.Loose = nil
		}
	}
}

// Settled closes a print. It is booked once the grace period has passed.
func (l *Ledger) Settled(device, jobID, name, outcome string, started, ended, now time.Time) {
	j, ok := l.Jobs[jobID]
	if !ok {
		// The start was never seen (the hub was installed mid-print, or the
		// replay window had moved on): the end is still worth booking.
		j = &Job{ID: jobID, Device: device, Name: name, Started: started}
		l.Jobs[jobID] = j
		l.claimLoose(j)
	}
	if j.Ended != nil {
		return
	}
	j.Ended, j.Outcome = &ended, outcome
	at := now.Add(l.Grace)
	j.FinalizeAt = &at
}

// Due lists the prints whose grace period is over, oldest first.
func (l *Ledger) Due(now time.Time) []*Job {
	var out []*Job
	for _, j := range l.Jobs {
		if j.FinalizeAt != nil && !now.Before(*j.FinalizeAt) {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Started.Before(out[b].Started) })

	return out
}

// Open lists the prints not yet booked.
func (l *Ledger) Open() []*Job {
	out := make([]*Job, 0, len(l.Jobs))
	for _, j := range l.Jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Started.Before(out[b].Started) })

	return out
}

// Finalize closes one due print and returns what it used. The hub feeds the
// printer's current tool tree in through Apply first, so a reading the stream
// never carried still counts.
func (l *Ledger) Finalize(jobID string, now time.Time) []Booking {
	j, ok := l.Jobs[jobID]
	if !ok {
		return nil
	}
	delete(l.Jobs, jobID)

	base := Booking{
		JobID: j.ID, Device: j.Device, JobName: j.Name, Started: j.Started,
		Ended: j.Ended, Outcome: j.Outcome, State: StatePending, Created: now,
	}

	var out []Booking
	if l.IsBambu(j.Device) {
		out = l.finalizeBambu(j, base)
	} else {
		keys := make([]string, 0, len(j.MM))
		for k := range j.MM {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b := base
			b.Key, b.LengthMM = k, round(j.MM[k], 1)
			out = append(out, b)
		}
		if j.Unmatched > 0 {
			b := base
			b.LengthMM, b.State = round(j.Unmatched, 1), StateUnmatched
			b.Note = "no tagged spool was loaded"
			out = append(out, b)
		}
	}

	for i := range out {
		l.seq++
		out[i].ID = fmt.Sprintf("%s-%d", j.ID, i)
	}

	return out
}

// finalizeBambu books every whole percent each tagged tray dropped since its
// last booking.
func (l *Ledger) finalizeBambu(j *Job, base Booking) []Booking {
	var out []Booking
	for _, t := range l.ToolsOf(j.Device) {
		key := l.KeyOf(t)
		if key == "" || t.Remain == nil {
			continue
		}
		now := *t.Remain
		last, seen := l.Baselines[key]
		l.Baselines[key] = now
		if !seen || now >= last {
			continue
		}
		b := base
		b.Key, b.Tool, b.Percent = key, t.ID, last-now
		if t.FullWeight != nil {
			b.WeightG = round(b.Percent/100*(*t.FullWeight), 1)
		}
		out = append(out, b)
	}

	return out
}

func round(v float64, places int) float64 {
	p := 1.0
	for range places {
		p *= 10
	}
	if v < 0 {
		return -float64(int64(-v*p+0.5)) / p
	}

	return float64(int64(v*p+0.5)) / p
}

func isNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))

	return s == "" || s == "null"
}

func number(raw json.RawMessage) (float64, bool) {
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, false
	}

	return v, true
}

func text(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	s = strings.TrimSpace(s)
	if strings.Trim(s, "0") == "" {
		return "" // an all-zero uid is Bambu's word for no tag
	}

	return s
}
