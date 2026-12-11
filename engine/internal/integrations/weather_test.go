package integrations

import (
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func TestWeatherNeedsItsOwnGrant(t *testing.T) {
	h := newHarness(t, nil)
	_, mapsOnly := h.addClient(t, "Maps only", identity.Maps, identity.Location)
	_, weather := h.addClient(t, "Weather", identity.Weather)
	place := map[string]any{"city": "Example City", "country": "Example Country"}

	for _, tool := range []string{"weather_get_current", "weather_get_forecast"} {
		_, err := h.runAs(t, mapsOnly, tool, place)
		wantCode(t, err, tools.CodeIntegrationDenied)
	}
	if h.bridge.count() != 0 {
		t.Fatal("a client without the weather grant reached the native bridge")
	}
	mustOKPair(t)(h.runAs(t, weather, "weather_get_current", place))

	if err := h.store.SetIntegrationEnabled(identity.Weather, false); err != nil {
		t.Fatal(err)
	}
	_, err := h.runAs(t, weather, "weather_get_forecast", place)
	wantCode(t, err, tools.CodeIntegrationDenied)
	if h.bridge.count() != 1 {
		t.Fatal("a globally disabled integration reached the native bridge")
	}
}

func TestWeatherValidationAndForwarding(t *testing.T) {
	h := newHarness(t, nil)
	for name, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"missing city":       {"weather_get_current", map[string]any{"country": "Example Country"}},
		"blank country":      {"weather_get_current", map[string]any{"city": "Example City", "country": "  "}},
		"long state":         {"weather_get_current", map[string]any{"city": "Example City", "state": strings.Repeat("s", 101), "country": "Example Country"}},
		"long city":          {"weather_get_forecast", map[string]any{"city": strings.Repeat("c", 201), "country": "Example Country"}},
		"unknown type":       {"weather_get_forecast", map[string]any{"city": "Example City", "country": "Example Country", "type": "weekly"}},
		"limit out of range": {"weather_get_forecast", map[string]any{"city": "Example City", "country": "Example Country", "limit": 51}},
	} {
		_, err := h.run(t, c.tool, c.args)
		if err == nil || err.Code != tools.CodeInvalidInput {
			t.Errorf("%s: got %v, want invalid_input", name, err)
		}
	}
	if h.bridge.count() != 0 {
		t.Fatal("invalid input reached the native bridge")
	}

	mustOKPair(t)(h.run(t, "weather_get_current", map[string]any{"city": " Example City ", "state": " ", "country": "Example Country"}))
	call := h.bridge.last(t)
	if call.op != "weather.current" || call.params["city"] != "Example City" || call.params["country"] != "Example Country" ||
		call.params["state"] != nil || call.params["timeout_seconds"] != float64(60) || call.opts.Timeout < 90*time.Second {
		t.Fatalf("current call = %#v %+v", call.params, call.opts)
	}

	mustOKPair(t)(h.run(t, "weather_get_forecast", map[string]any{"city": "Example City", "state": "Example State", "country": "Example Country"}))
	call = h.bridge.last(t)
	if call.op != "weather.forecast" || call.params["type"] != "daily" || call.params["state"] != "Example State" || call.params["limit"] != nil {
		t.Fatalf("forecast call = %#v", call.params)
	}

	mustOKPair(t)(h.run(t, "weather_get_forecast", map[string]any{"city": "Example City", "country": "Example Country", "type": "hourly", "limit": 6}))
	call = h.bridge.last(t)
	if call.params["type"] != "hourly" || call.params["limit"] != float64(6) {
		t.Fatalf("hourly call = %#v", call.params)
	}
}
