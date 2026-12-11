package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// Location Services authorizes the Footbridge app itself, not helper processes
// it starts, so each location fix is read by the app. The engine sends a
// location.request event over the control channel and the app answers with
// the location.result operation.

const (
	locationRequestEvent = "location.request"
	locationResultOp     = "location.result"
)

type locationRequests struct {
	mu      sync.Mutex
	pending map[string]chan locationReply
}

type locationReply struct {
	result map[string]json.RawMessage
	err    error
}

type locationResultParams struct {
	ID     string                     `json:"id"`
	Result map[string]json.RawMessage `json:"result,omitempty"`
	Error  *ControlError              `json:"error,omitempty"`
}

// currentLocation asks the app for one location fix at the given precision
// and waits until ctx ends. The integration checks the answer.
func (d *Daemon) currentLocation(ctx context.Context, precision identity.LocationPrecision) (map[string]json.RawMessage, error) {
	d.mu.Lock()
	connected := d.controlActive
	d.mu.Unlock()
	if !connected {
		return nil, &tools.Error{Code: tools.CodeAppNotRunning, Message: "the Footbridge app is not connected, so the location can't be read", Retryable: true}
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(random)
	reply := make(chan locationReply, 1)
	d.locations.mu.Lock()
	if d.locations.pending == nil {
		d.locations.pending = map[string]chan locationReply{}
	}
	d.locations.pending[id] = reply
	d.locations.mu.Unlock()
	defer func() {
		d.locations.mu.Lock()
		delete(d.locations.pending, id)
		d.locations.mu.Unlock()
	}()

	d.Notify(locationRequestEvent, map[string]string{"id": id, "precision": string(precision)})
	select {
	case r := <-reply:
		return r.result, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// locationResult delivers the app's answer to a waiting location request.
func (d *Daemon) locationResult(_ context.Context, raw json.RawMessage) (any, error) {
	var p locationResultParams
	if err := Decode(raw, &p); err != nil || p.ID == "" || (p.Result == nil) == (p.Error == nil) {
		return nil, &ControlError{Code: "invalid", Message: "location.result needs an id and either a result or an error"}
	}
	d.locations.mu.Lock()
	reply, ok := d.locations.pending[p.ID]
	d.locations.mu.Unlock()
	if !ok {
		return nil, &ControlError{Code: "not_found", Message: "no location request is waiting for this answer"}
	}
	answer := locationReply{result: p.Result}
	if p.Error != nil {
		answer = locationReply{err: native.ErrorFromCode(p.Error.Code, p.Error.Message)}
	}
	select {
	case reply <- answer:
	default:
	}
	return nil, nil
}
