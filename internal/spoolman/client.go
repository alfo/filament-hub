// Package spoolman is the part of Spoolman's API the hub uses: finding a
// spool by its tag and booking what a print used.
package spoolman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is a spool Spoolman does not have.
var ErrNotFound = errors.New("spoolman: no such spool")

// Spool is one spool, with the fields the hub reads.
type Spool struct {
	ID              int               `json:"id"`
	Filament        Filament          `json:"filament"`
	RemainingWeight *float64          `json:"remaining_weight"`
	InitialWeight   *float64          `json:"initial_weight"`
	UsedWeight      float64           `json:"used_weight"`
	LastUsed        *time.Time        `json:"last_used"`
	Location        string            `json:"location"`
	Archived        bool              `json:"archived"`
	Extra           map[string]string `json:"extra"`
	Tags            []Tag             `json:"tags"`
}

// Filament is the filament a spool holds.
type Filament struct {
	ID       int      `json:"id"`
	Name     string   `json:"name"`
	Material string   `json:"material"`
	Weight   *float64 `json:"weight"`
	ColorHex string   `json:"color_hex"`
	Vendor   *Vendor  `json:"vendor"`
}

// Vendor makes a filament.
type Vendor struct {
	Name string `json:"name"`
}

// Tag is an NFC/RFID tag linked to a spool.
type Tag struct {
	UID string `json:"uid"`
}

// Label is how the page names a spool: "Prusament PETG Galaxy Black".
func (s Spool) Label() string {
	parts := []string{}
	if s.Filament.Vendor != nil && s.Filament.Vendor.Name != "" {
		parts = append(parts, s.Filament.Vendor.Name)
	}
	if s.Filament.Name != "" {
		parts = append(parts, s.Filament.Name)
	} else if s.Filament.Material != "" {
		parts = append(parts, s.Filament.Material)
	}
	if len(parts) == 0 {
		return "Spool " + strconv.Itoa(s.ID)
	}

	return strings.Join(parts, " ")
}

// FullWeight is the spool's net filament weight when full, or 0 when Spoolman
// doesn't know it.
func (s Spool) FullWeight() float64 {
	switch {
	case s.InitialWeight != nil && *s.InitialWeight > 0:
		return *s.InitialWeight
	case s.Filament.Weight != nil && *s.Filament.Weight > 0:
		return *s.Filament.Weight
	}

	return 0
}

// ExtraText decodes one extra field. Spoolman stores every value JSON-encoded,
// so a text field reads "\"value\"".
func (s Spool) ExtraText(field string) string {
	raw, ok := s.Extra[field]
	if !ok {
		return ""
	}
	var v string
	if json.Unmarshal([]byte(raw), &v) == nil {
		return strings.TrimSpace(v)
	}

	return strings.Trim(strings.TrimSpace(raw), `"`)
}

// Client talks to one Spoolman.
type Client struct {
	base string
	http *http.Client
}

// New returns a client for Spoolman at base, such as http://spoolman.local:7912.
func New(base string) *Client {
	return &Client{
		base: strings.TrimRight(base, "/") + "/api/v1",
		http: &http.Client{Timeout: 15 * time.Second},
	}
}

// Spools lists every spool that isn't archived.
func (c *Client) Spools(ctx context.Context) ([]Spool, error) {
	var out []Spool
	err := c.do(ctx, http.MethodGet, "/spool", nil, &out)

	return out, err
}

// ByTag is the spool a tag uid is linked to. Spoolman ignores separators and
// case in the uid.
func (c *Client) ByTag(ctx context.Context, uid string) (Spool, error) {
	var out []Spool
	if err := c.do(ctx, http.MethodGet, "/spool?tag="+url.QueryEscape(uid), nil, &out); err != nil {
		return Spool{}, err
	}
	if len(out) == 0 {
		return Spool{}, ErrNotFound
	}

	return out[0], nil
}

// Get reads one spool.
func (c *Client) Get(ctx context.Context, id int) (Spool, error) {
	var out Spool
	err := c.do(ctx, http.MethodGet, "/spool/"+strconv.Itoa(id), nil, &out)

	return out, err
}

// UseLength books millimetres of filament. Spoolman turns them into grams
// from the filament's diameter and density.
func (c *Client) UseLength(ctx context.Context, id int, mm float64) (Spool, error) {
	var out Spool
	err := c.do(ctx, http.MethodPut, "/spool/"+strconv.Itoa(id)+"/use", map[string]float64{"use_length": mm}, &out)

	return out, err
}

// UseWeight books grams of filament.
func (c *Client) UseWeight(ctx context.Context, id int, g float64) (Spool, error) {
	var out Spool
	err := c.do(ctx, http.MethodPut, "/spool/"+strconv.Itoa(id)+"/use", map[string]float64{"use_weight": g}, &out)

	return out, err
}

// Change is an edit to a spool. Fields left nil stay as they are; an empty
// Location clears it.
type Change struct {
	Location        *string  `json:"location,omitempty"`
	Archived        *bool    `json:"archived,omitempty"`
	RemainingWeight *float64 `json:"remaining_weight,omitempty"`
}

// Update edits a spool. Spoolman turns a remaining weight into used weight
// from the spool's initial weight, so it needs the filament's weight set.
func (c *Client) Update(ctx context.Context, id int, ch Change) (Spool, error) {
	var out Spool
	err := c.do(ctx, http.MethodPatch, "/spool/"+strconv.Itoa(id), ch, &out)

	return out, err
}

func (c *Client) do(ctx context.Context, method, path string, body, into any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("spoolman: %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("spoolman: %s %s: read: %w", method, path, err)
	}
	if res.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("spoolman: %s %s: %s: %.300s", method, path, res.Status, payload)
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(payload, into); err != nil {
		return fmt.Errorf("spoolman: %s %s: decode: %w", method, path, err)
	}

	return nil
}
