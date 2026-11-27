package spoolman

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestExtraTextDecodesJSONEncodedValues(t *testing.T) {
	s := Spool{Extra: map[string]string{"opentag_instance_uuid": `"7f3c2a10"`, "n": "42"}}
	if got := s.ExtraText("opentag_instance_uuid"); got != "7f3c2a10" {
		t.Fatalf("got %q", got)
	}
	if got := s.ExtraText("n"); got != "42" {
		t.Fatalf("got %q", got)
	}
	if got := s.ExtraText("missing"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestUseSendsLengthAndWeight(t *testing.T) {
	var bodies []map[string]float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/spool/7/use" {
			http.NotFound(w, r)

			return
		}
		var b map[string]float64
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		_, _ = w.Write([]byte(`{"id":7}`))
	}))
	defer srv.Close()

	c := New(srv.URL)
	if _, err := c.UseLength(context.Background(), 7, 1229); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UseWeight(context.Background(), 7, 30); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || bodies[0]["use_length"] != 1229 || bodies[1]["use_weight"] != 30 {
		t.Fatalf("bodies = %v", bodies)
	}
	if _, err := c.Get(context.Background(), 8); err != ErrNotFound {
		t.Fatalf("missing spool: %v", err)
	}
}

// Against a real Spoolman 0.27.1 of our own: SPOOLMAN_TEST_URL, never the
// one in use. test/rig/rig.sh starts one on 127.0.0.1:17912.
func TestAgainstSpoolman(t *testing.T) {
	base := os.Getenv("SPOOLMAN_TEST_URL")
	if base == "" {
		t.Skip("SPOOLMAN_TEST_URL is not set")
	}
	ctx := context.Background()
	id := Fixture(t, base, FixtureSpool{UUID: "test-" + fmt.Sprint(time.Now().UnixNano()), TagUID: fmt.Sprintf("AB%014X", time.Now().UnixNano())})

	c := New(base)
	before, err := c.Get(ctx, id.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := before.ExtraText("opentag_instance_uuid"); got != id.UUID {
		t.Fatalf("extra = %q, want %q", got, id.UUID)
	}
	byTag, err := c.ByTag(ctx, id.TagUID)
	if err != nil || byTag.ID != id.ID {
		t.Fatalf("by tag: %+v, %v", byTag, err)
	}

	after, err := c.UseLength(ctx, id.ID, 1229)
	if err != nil {
		t.Fatal(err)
	}
	// 1229 mm of 1.75 mm PETG at 1.27 g/cm³ is 3.754 g.
	used := after.UsedWeight - before.UsedWeight
	if math.Abs(used-3.754) > 0.01 {
		t.Fatalf("1229 mm booked as %.3f g, want 3.754 g", used)
	}
	if after.LastUsed == nil {
		t.Fatalf("last_used not set after a use")
	}

	loc, left, archived := "Dry box", 412.5, true
	edited, err := c.Update(ctx, id.ID, Change{Location: &loc, RemainingWeight: &left})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Location != loc || edited.RemainingWeight == nil || math.Abs(*edited.RemainingWeight-left) > 0.001 {
		t.Fatalf("after the edit: location %q, remaining %v", edited.Location, edited.RemainingWeight)
	}
	if edited, err = c.Update(ctx, id.ID, Change{Archived: &archived}); err != nil || !edited.Archived {
		t.Fatalf("archive: %+v, %v", edited.Archived, err)
	}
	if edited.Location != loc {
		t.Fatalf("archiving changed the location to %q", edited.Location)
	}
}

// FixtureSpool is a spool the tests create in a Spoolman of their own.
type FixtureSpool struct {
	ID     int
	UUID   string
	TagUID string
}

// Fixture creates a vendor, a PETG filament and a spool carrying the given
// OpenPrintTag uuid and tag uid. It makes the extra field if it is missing.
func Fixture(t testing.TB, base string, s FixtureSpool) FixtureSpool {
	t.Helper()
	post := func(path string, body any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		res, err := http.Post(base+"/api/v1"+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode/100 != 2 {
			t.Fatalf("POST %s: %s %v", path, res.Status, out)
		}

		return out
	}
	post("/field/spool/opentag_instance_uuid", map[string]any{"name": "OpenPrintTag instance", "field_type": "text"})
	post("/field/spool/tag", map[string]any{"name": "Bambu tray UUID", "field_type": "text"})
	vendor := post("/vendor", map[string]any{"name": "Prusament"})
	filament := post("/filament", map[string]any{
		"name": "PETG Galaxy Black", "material": "PETG", "vendor_id": vendor["id"],
		"density": 1.27, "diameter": 1.75, "weight": 1000,
	})
	extra := map[string]string{}
	if s.UUID != "" {
		extra["opentag_instance_uuid"] = `"` + s.UUID + `"`
	}
	spool := post("/spool", map[string]any{"filament_id": filament["id"], "initial_weight": 1000, "extra": extra})
	s.ID = int(spool["id"].(float64))
	if s.TagUID != "" {
		post(fmt.Sprintf("/spool/%d/tag", s.ID), map[string]any{"uid": s.TagUID})
	}

	return s
}
