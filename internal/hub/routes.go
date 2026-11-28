package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alfo/filament-hub/internal/ledger"
	"github.com/alfo/filament-hub/internal/spoolman"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
)

// ToolView is one tool as the page shows it.
type ToolView struct {
	ID       string     `json:"id"`
	Key      string     `json:"key,omitempty"`
	Material string     `json:"material,omitempty"`
	Remain   *float64   `json:"remain_percent,omitempty"`
	Spool    *SpoolView `json:"spool,omitempty"`
}

// SpoolView is a Spoolman spool as the page shows it.
type SpoolView struct {
	ID        int      `json:"id"`
	Label     string   `json:"label"`
	Material  string   `json:"material,omitempty"`
	Colour    string   `json:"colour,omitempty"`
	Remaining *float64 `json:"remaining_g,omitempty"`
	Location  string   `json:"location,omitempty"`
	// For the Spools page.
	Vendor   string     `json:"vendor,omitempty"`
	Filament string     `json:"filament,omitempty"`
	Full     float64    `json:"full_g,omitempty"`
	LastUsed *time.Time `json:"last_used,omitempty"`
	Tagged   bool       `json:"tagged,omitempty"`
	LoadedOn string     `json:"loaded_on,omitempty"`
}

// DeviceView is one printer as the page shows it.
type DeviceView struct {
	ID     string     `json:"id"`
	Name   string     `json:"name,omitempty"`
	Driver string     `json:"driver,omitempty"`
	Mode   string     `json:"mode"`
	Tools  []ToolView `json:"tools"`
	Line   string     `json:"line"`
}

// JobView is a print not yet booked.
type JobView struct {
	ID      string     `json:"id"`
	Device  string     `json:"device"`
	Name    string     `json:"name,omitempty"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	MM      float64    `json:"mm_so_far"`
}

// Status is what GET /status answers. It names only the printers the
// caller may observe, and never Spoolman's address, which can hold a password.
type Status struct {
	SpoolmanError string       `json:"spoolman_error,omitempty"`
	Devices       []DeviceView `json:"devices"`
	Open          []JobView    `json:"open"`
	Waiting       int          `json:"waiting"`
}

func spoolView(s spoolman.Spool) *SpoolView {
	v := &SpoolView{
		ID: s.ID, Label: s.Label(), Material: s.Filament.Material, Colour: s.Filament.ColorHex,
		Remaining: s.RemainingWeight, Location: s.Location,
		Filament: s.Filament.Name, Full: s.FullWeight(), LastUsed: s.LastUsed, Tagged: len(s.Tags) > 0,
	}
	if s.Filament.Vendor != nil {
		v.Vendor = s.Filament.Vendor.Name
	}

	return v
}

// listed is a spool as the Spools page shows it.
func (h *Hub) listed(s spoolman.Spool, loaded map[int]string) *SpoolView {
	v := spoolView(s)
	v.LoadedOn = loaded[s.ID]
	// Tagged however the hub can match it: a linked tag, or the OpenPrintTag
	// or Bambu uuid in its extra fields.
	v.Tagged = v.Tagged || s.ExtraText(h.set.OpenTagField) != "" || s.ExtraText(h.set.BambuUUIDField) != ""

	return v
}

// ErrInvalidChange is an edit the hub won't pass to Spoolman.
var ErrInvalidChange = errors.New("invalid change")

// ChangeSpool edits a spool's location, archived flag or grams left in
// Spoolman, and returns it as the Spools page shows it.
func (h *Hub) ChangeSpool(r *http.Request, id int, ch spoolman.Change) (*SpoolView, error) {
	ctx := r.Context()
	switch {
	case ch.Location == nil && ch.Archived == nil && ch.RemainingWeight == nil:
		return nil, fmt.Errorf("%w: nothing to change", ErrInvalidChange)
	case ch.Location != nil && len(*ch.Location) > 200:
		return nil, fmt.Errorf("%w: the location is longer than 200 characters", ErrInvalidChange)
	case ch.RemainingWeight != nil && (*ch.RemainingWeight < 0 || *ch.RemainingWeight > 100000):
		return nil, fmt.Errorf("%w: grams left is between 0 and 100000", ErrInvalidChange)
	}
	if ch.Location != nil {
		loc := strings.TrimSpace(*ch.Location)
		ch.Location = &loc
	}
	if ch.RemainingWeight != nil {
		s, err := h.sm.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if s.FullWeight() == 0 {
			return nil, fmt.Errorf("%w: Spoolman has no full weight for this spool, so grams left can't be set", ErrInvalidChange)
		}
	}
	s, err := h.sm.Update(ctx, id, ch)
	h.invalidateSpools()
	if err != nil {
		return nil, err
	}
	spools, _ := h.spools(ctx, false)

	return h.listed(s, h.loadedOn(spools, h.observable(r, h.deviceIDs()))), nil
}

// deviceIDs is every printer the hub follows.
func (h *Hub) deviceIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	ids := make([]string, 0, len(h.led.Devices))
	for id := range h.led.Devices {
		ids = append(ids, id)
	}

	return ids
}

// loadedOn names, per Spoolman spool id, the printer (and AMS tray) it is
// loaded on now, among the printers in seen.
func (h *Hub) loadedOn(spools []spoolman.Spool, seen map[string]bool) map[int]string {
	h.mu.Lock()
	type tool struct{ key, where string }
	var tools []tool
	for id, d := range h.led.Devices {
		if !seen[id] {
			continue
		}
		name := d.Name
		if name == "" {
			name = id
		}
		bambu := h.led.IsBambu(id)
		for _, t := range h.led.ToolsOf(id) {
			key := h.led.KeyOf(t)
			if key == "" {
				continue
			}
			where := name
			if bambu {
				where = name + ", tray " + t.ID
			}
			tools = append(tools, tool{key, where})
		}
	}
	h.mu.Unlock()

	out := map[int]string{}
	for _, t := range tools {
		if s, ok := h.match(t.key, spools); ok {
			out[s.ID] = t.where
		}
	}

	return out
}

// Status gathers the page's view of every printer the caller may observe.
func (h *Hub) Status(r *http.Request) Status {
	ctx := r.Context()
	spools, err := h.spools(ctx, false)
	st := Status{}
	if err != nil {
		st.SpoolmanError = err.Error()
	}

	seen := h.observable(r, h.deviceIDs())

	h.mu.Lock()
	ids := make([]string, 0, len(seen))
	for id := range h.led.Devices {
		if seen[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	type pending struct {
		dv  int
		key string
	}
	for _, id := range ids {
		d := h.led.Devices[id]
		dv := DeviceView{ID: id, Name: d.Name, Driver: d.Driver, Mode: h.set.PrusaMode}
		if h.led.IsBambu(id) {
			dv.Mode = h.set.BambuMode
		}
		for _, t := range h.led.ToolsOf(id) {
			key := h.led.KeyOf(t)
			if h.led.IsBambu(id) && key == "" && t.Material == "" {
				continue // an empty tray
			}
			dv.Tools = append(dv.Tools, ToolView{ID: t.ID, Key: key, Material: t.Material, Remain: t.Remain})
		}
		st.Devices = append(st.Devices, dv)
	}
	for _, j := range h.led.Open() {
		if !seen[j.Device] {
			continue
		}
		var mm float64
		for _, v := range j.MM {
			mm += v
		}
		st.Open = append(st.Open, JobView{ID: j.ID, Device: j.Device, Name: j.Name, Started: j.Started, Ended: j.Ended, MM: mm + j.Unmatched})
	}
	for _, b := range h.bookings {
		if b.State == ledger.StateUnmatched && seen[b.Device] {
			st.Waiting++
		}
	}
	h.mu.Unlock()

	for i := range st.Devices {
		for k := range st.Devices[i].Tools {
			tv := &st.Devices[i].Tools[k]
			if s, ok := h.match(tv.Key, spools); ok {
				tv.Spool = spoolView(s)
			}
		}
		st.Devices[i].Line = line(st.Devices[i])
	}

	return st
}

// match finds a tool's spool in the cached list, or by tag for a Bambu tray.
func (h *Hub) match(key string, spools []spoolman.Spool) (spoolman.Spool, bool) {
	kind, value, ok := strings.Cut(key, ":")
	if !ok {
		return spoolman.Spool{}, false
	}
	for _, s := range spools {
		switch kind {
		case ledger.KindOpenTag:
			if strings.EqualFold(s.ExtraText(h.set.OpenTagField), value) {
				return s, true
			}
		case ledger.KindBambuUUID:
			if strings.EqualFold(s.ExtraText(h.set.BambuUUIDField), value) {
				return s, true
			}
		case ledger.KindTag:
			for _, t := range s.Tags {
				if normalUID(t.UID) == normalUID(value) {
					return s, true
				}
			}
		}
	}

	return spoolman.Spool{}, false
}

func normalUID(uid string) string {
	return strings.ToUpper(strings.NewReplacer(":", "", "-", "", " ", "").Replace(uid))
}

// line is the one line on a printer's card: the spool on the active tool, or
// every loaded tray for an AMS.
func line(d DeviceView) string {
	var parts []string
	for _, t := range d.Tools {
		switch {
		case t.Spool != nil && t.Spool.Remaining != nil:
			parts = append(parts, fmt.Sprintf("%s · %.0f g", t.Spool.Label, *t.Spool.Remaining))
		case t.Spool != nil:
			parts = append(parts, t.Spool.Label)
		case t.Key != "":
			parts = append(parts, "No spool matched")
		case t.Material != "" && t.Material != "---":
			parts = append(parts, t.Material+", no tag")
		}
	}
	if len(parts) == 0 {
		return "No spool loaded"
	}
	s := strings.Join(parts, "; ")
	if d.Mode == ModeShadow {
		s += " (counting only)"
	}

	return s
}

// Routes is the module's HTTP surface. The host mounts it under
// /api/v1/modules/<namespace>/ and checks the caller first.
func (h *Hub) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, h.Status(r))
	})

	mux.HandleFunc("GET /devices/{id}/line", func(w http.ResponseWriter, r *http.Request) {
		for _, d := range h.Status(r).Devices {
			if d.ID == r.PathValue("id") {
				answer(w, http.StatusOK, map[string]string{"line": d.Line})

				return
			}
		}
		answer(w, http.StatusOK, map[string]string{"line": ""})
	})

	mux.HandleFunc("GET /bookings", func(w http.ResponseWriter, r *http.Request) {
		limit := 100
		if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 500 {
			limit = v
		}
		all := h.Bookings(0)
		ids := make([]string, 0, len(all))
		for _, b := range all {
			ids = append(ids, b.Device)
		}
		seen := h.observable(r, unique(ids))
		list := all[:0]
		for _, b := range all {
			if seen[b.Device] {
				list = append(list, b)
			}
		}
		if state := r.URL.Query().Get("state"); state != "" {
			kept := list[:0]
			for _, b := range list {
				if b.State == state {
					kept = append(kept, b)
				}
			}
			list = kept
		}
		if len(list) > limit {
			list = list[:limit]
		}
		answer(w, http.StatusOK, map[string]any{"bookings": list})
	})

	mux.HandleFunc("POST /bookings/{id}/assign", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SpoolID int `json:"spool_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.SpoolID <= 0 {
			problem(w, http.StatusBadRequest, "filament-hub/INVALID_SPOOL", "spool_id is the Spoolman id of the spool to book on")

			return
		}
		if !h.mayOperateBooking(w, r) {
			return
		}
		b, err := h.Assign(r.Context(), r.PathValue("id"), body.SpoolID)
		switch {
		case errors.Is(err, ErrNoBooking):
			problem(w, http.StatusNotFound, "filament-hub/NO_BOOKING", err.Error())
		case errors.Is(err, ErrNotAssignable):
			problem(w, http.StatusConflict, "filament-hub/NOT_ASSIGNABLE", err.Error())
		case errors.Is(err, spoolman.ErrNotFound):
			problem(w, http.StatusUnprocessableEntity, "filament-hub/NO_SPOOL", err.Error())
		case err != nil:
			problem(w, http.StatusBadGateway, "filament-hub/SPOOLMAN", err.Error())
		default:
			answer(w, http.StatusOK, b)
		}
	})

	mux.HandleFunc("GET /spools", func(w http.ResponseWriter, r *http.Request) {
		spools, err := h.spools(r.Context(), false)
		if err != nil {
			problem(w, http.StatusBadGateway, "filament-hub/SPOOLMAN", err.Error())

			return
		}
		loaded := h.loadedOn(spools, h.observable(r, h.deviceIDs()))
		out := make([]*SpoolView, 0, len(spools))
		for _, s := range spools {
			if !s.Archived {
				out = append(out, h.listed(s, loaded))
			}
		}
		answer(w, http.StatusOK, map[string]any{"spools": out})
	})

	mux.HandleFunc("PATCH /spools/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id <= 0 {
			problem(w, http.StatusNotFound, "filament-hub/NO_SPOOL", "no such spool")

			return
		}
		var body struct {
			Location   *string  `json:"location"`
			Archived   *bool    `json:"archived"`
			RemainingG *float64 `json:"remaining_g"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			problem(w, http.StatusBadRequest, "filament-hub/INVALID_CHANGE", "the body is {location, archived, remaining_g}, each optional")

			return
		}
		ch := spoolman.Change{Location: body.Location, Archived: body.Archived, RemainingWeight: body.RemainingG}
		s, err := h.ChangeSpool(r, id, ch)
		switch {
		case errors.Is(err, ErrInvalidChange):
			problem(w, http.StatusBadRequest, "filament-hub/INVALID_CHANGE", err.Error())
		case errors.Is(err, spoolman.ErrNotFound):
			problem(w, http.StatusNotFound, "filament-hub/NO_SPOOL", "no such spool")
		case err != nil:
			problem(w, http.StatusBadGateway, "filament-hub/SPOOLMAN", err.Error())
		default:
			answer(w, http.StatusOK, s)
		}
	})

	return mux
}

// mayOperateBooking refuses, and answers false, unless the caller may operate
// the printer the booking belongs to. A caller who may not even observe that
// printer is told there is no such booking.
func (h *Hub) mayOperateBooking(w http.ResponseWriter, r *http.Request) bool {
	device, ok := h.BookingDevice(r.PathValue("id"))
	person := routesapi.PrincipalOf(r)
	if ok {
		operate, err := h.rights.may(r.Context(), person, actionOperate, device)
		if err != nil {
			h.logf("%v", err)
			problem(w, http.StatusServiceUnavailable, "filament-hub/ACCESS_UNKNOWN", ErrUndecided.Error()+". Try again in a moment.")

			return false
		}
		if operate {
			return true
		}
		observe, err := h.rights.may(r.Context(), person, actionObserve, device)
		if err == nil && observe {
			problem(w, http.StatusForbidden, "filament-hub/NOT_ALLOWED", "you may see this printer but not operate it, so you can't pick a spool for its prints")

			return false
		}
	}
	problem(w, http.StatusNotFound, "filament-hub/NO_BOOKING", ErrNoBooking.Error())

	return false
}

func unique(ids []string) []string {
	seen := map[string]bool{}
	out := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}

	return out
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code, "detail": detail,
	})
}
