package daemon

import (
	"context"
	"encoding/json"
)

// registerWhatsAppSendOps lets the app show the send shortcut's state and send
// the owner's test message, which is how a Shortcuts permission prompt gets answered.
func (d *Daemon) registerWhatsAppSendOps() {
	d.AddStatus("whatsapp_send", func() any { return d.whatsapp.Status() })
	d.RegisterOp("whatsapp.send_status", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Refresh bool `json:"refresh"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if in.Refresh {
			return d.whatsapp.Refresh(ctx), nil
		}
		return d.whatsapp.Status(), nil
	})
	d.RegisterOp("whatsapp.send_test", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Phone string `json:"phone"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		return d.whatsapp.Test(ctx, in.Phone)
	})
}
