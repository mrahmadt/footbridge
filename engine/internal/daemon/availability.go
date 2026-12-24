package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// availabilityTTL bounds how long an installation check is reused. Each
// client connection lists tools once, so a short cache keeps connections fast
// without hiding a newly installed app for long.
const availabilityTTL = 30 * time.Second

// errWhatsAppNotInstalled is returned for WhatsApp tools while WhatsApp for
// Mac is missing. It is written to be passed straight to the owner.
var errWhatsAppNotInstalled = &tools.Error{
	Code:    tools.CodeSourceUnavailable,
	Message: "WhatsApp for Mac isn't installed. Install it from the App Store, turn WhatsApp on in Footbridge, then reconnect this client.",
	Details: map[string]any{"reason": "not_installed"},
}

// appAvailability reports whether integrations that read a third-party app
// can run on this Mac. Only WhatsApp depends on one. The check asks the
// native bridge whether the app is installed; it never reads the app's data.
type appAvailability struct {
	d *Daemon

	mu        sync.Mutex
	checkedAt time.Time
	installed bool
}

// available is the executor's availability hook.
func (a *appAvailability) available(integration identity.Integration) error {
	if integration != identity.WhatsApp {
		return nil
	}
	if !a.whatsAppInstalled(false) {
		return errWhatsAppNotInstalled
	}
	return nil
}

// whatsAppInstalled checks the installation, reusing a recent answer unless
// fresh is set. A failed check counts as installed so a bridge hiccup never
// hides tools; the tools then report their own errors. When WhatsApp is
// missing while its switch is on, the switch is turned off and stays off.
func (a *appAvailability) whatsAppInstalled(fresh bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.d.opts.Now()
	if !fresh && !a.checkedAt.IsZero() && now.Sub(a.checkedAt) < availabilityTTL {
		return a.installed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out struct {
		Installed *bool `json:"installed"`
	}
	installed := true
	if err := a.d.bridge.Call(ctx, "whatsapp.status", map[string]any{}, &out); err == nil && out.Installed != nil {
		installed = *out.Installed
	}
	a.checkedAt = a.d.opts.Now()
	a.installed = installed
	if !installed {
		if enabled, _ := a.d.store.IntegrationEnabled(identity.WhatsApp); enabled {
			if err := a.d.store.SetIntegrationEnabled(identity.WhatsApp, false); err == nil {
				a.d.Logf("WhatsApp for Mac isn't installed; the WhatsApp integration was turned off")
				// Same follow-up as the owner turning it off: queued webhook
				// deliveries are cancelled and OAuth connections re-checked.
				go func() {
					for _, fn := range a.d.authChanged {
						fn()
					}
					a.d.Notify("status", a.d.Status())
				}()
			}
		}
	}
	return installed
}

// checkAtLaunch turns WhatsApp off if it was removed while Footbridge was not running.
func (a *appAvailability) checkAtLaunch() {
	if enabled, _ := a.d.store.IntegrationEnabled(identity.WhatsApp); enabled {
		a.whatsAppInstalled(true)
	}
}
