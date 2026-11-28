package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
)

// Asking the host what the person behind a request may do with each printer.
// Every route that names a printer, its jobs or the spools on it answers only
// for the printers that person may observe, and a booking is changed only by
// someone who may operate its printer.

// Access asks the host whether a subject may take an action on an object.
type Access interface {
	Check(ctx context.Context, params accessapi.CheckParams) (accessapi.Decision, error)
}

// The device actions the hub asks about. observe is in the manifest's
// permissions and operate in its checks.
const (
	actionObserve = "observe"
	actionOperate = "operate"
)

// keepFor is how long one answer from the host is kept.
const keepFor = 30 * time.Second

// ErrUndecided is a question the host could not answer. The route refuses
// rather than guess.
var ErrUndecided = errors.New("Connect could not say whether you may do this")

type question struct{ person, action, device string }

type answered struct {
	allowed bool
	until   time.Time
}

// rights keeps the host's answers for a while, so a page that asks about
// every printer every few seconds does not ask the host each time.
type rights struct {
	access Access
	now    func() time.Time

	mu   sync.Mutex
	kept map[question]answered
}

func newRights(access Access, now func() time.Time) *rights {
	return &rights{access: access, now: now, kept: map[question]answered{}}
}

// may answers whether person may take action on device. Nobody (a request
// that did not come through the host) may do anything. A failed question is
// an error and is not kept.
func (r *rights) may(ctx context.Context, person, action, device string) (bool, error) {
	if person == "" || r == nil || r.access == nil {
		return false, nil
	}

	key, now := question{person, action, device}, r.now()

	r.mu.Lock()
	k, ok := r.kept[key]
	r.mu.Unlock()

	if ok && now.Before(k.until) {
		return k.allowed, nil
	}

	decision, err := r.access.Check(ctx, accessapi.CheckParams{
		Subject: person, Action: action, ObjectType: "device", ObjectID: device,
	})
	if err != nil {
		return false, fmt.Errorf("%w: %s %s: %w", ErrUndecided, action, device, err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for other, a := range r.kept {
		if !now.Before(a.until) {
			delete(r.kept, other)
		}
	}

	r.kept[key] = answered{allowed: decision.Allowed, until: now.Add(keepFor)}

	return decision.Allowed, nil
}

// observable is the set of devices, among ids, that the person behind r may
// observe. A device the host could not answer for is left out.
func (h *Hub) observable(r *http.Request, ids []string) map[string]bool {
	person := routesapi.PrincipalOf(r)
	out := map[string]bool{}

	for _, id := range ids {
		ok, err := h.rights.may(r.Context(), person, actionObserve, id)
		if err != nil {
			h.logf("%v", err)

			continue
		}

		if ok {
			out[id] = true
		}
	}

	return out
}
