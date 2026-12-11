package integrations

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func TestMapsAndLocationAreSeparateGrants(t *testing.T) {
	locationCalls := 0
	h := newHarness(t, func(d *Deps) {
		d.CurrentLocation = func(ctx context.Context, precision identity.LocationPrecision) (map[string]json.RawMessage, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("the location request has no deadline")
			}
			locationCalls++
			return map[string]json.RawMessage{"latitude": json.RawMessage("51.5"), "longitude": json.RawMessage("-0.12"), "precision": json.RawMessage(`"precise"`)}, nil
		}
	})
	_, mapsOnly := h.addClient(t, "Maps only", identity.Maps)
	_, locationOnly := h.addClient(t, "Location only", identity.Location)

	_, err := h.runAs(t, mapsOnly, "location_get_current", map[string]any{})
	wantCode(t, err, tools.CodeIntegrationDenied)
	_, err = h.runAs(t, locationOnly, "maps_search_places", map[string]any{"query": "coffee"})
	wantCode(t, err, tools.CodeIntegrationDenied)
	_, err = h.runAs(t, locationOnly, "maps_get_address", map[string]any{"coordinates": map[string]any{"latitude": 1, "longitude": 2}})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if h.bridge.count() != 0 || locationCalls != 0 {
		t.Fatalf("denied calls reached the bridge %d time(s) and the app %d time(s)", h.bridge.count(), locationCalls)
	}

	mustOKPair(t)(h.runAs(t, mapsOnly, "maps_search_places", map[string]any{"query": "coffee"}))
	out := mustOKPair(t)(h.runAs(t, locationOnly, "location_get_current", map[string]any{}))
	if out["latitude"] != 51.5 || locationCalls != 1 || h.bridge.count() != 1 {
		t.Fatalf("location = %#v after %d app call(s) and %d bridge call(s)", out, locationCalls, h.bridge.count())
	}

	if err := h.store.SetIntegrationEnabled(identity.Location, false); err != nil {
		t.Fatal(err)
	}
	_, err = h.runAs(t, locationOnly, "location_get_current", map[string]any{})
	wantCode(t, err, tools.CodeIntegrationDenied)
	if locationCalls != 1 {
		t.Fatal("a globally disabled integration reached the app")
	}
}

func TestLocationPrecisionIsEnforcedPerClient(t *testing.T) {
	var asked identity.LocationPrecision
	var answer string
	h := newHarness(t, func(d *Deps) {
		d.CurrentLocation = func(_ context.Context, precision identity.LocationPrecision) (map[string]json.RawMessage, error) {
			asked = precision
			var fix map[string]json.RawMessage
			if err := json.Unmarshal([]byte(answer), &fix); err != nil {
				t.Fatal(err)
			}
			return fix, nil
		}
	})
	_, preciseClient := h.addClient(t, "Precise", identity.Location)
	approximate, approximateClient := h.addClient(t, "Approximate", identity.Location)
	if err := h.store.SetLocationPrecision(approximate, identity.LocationApproximate); err != nil {
		t.Fatal(err)
	}

	answer = `{"latitude": 51.50123, "longitude": -0.12345, "horizontal_accuracy_meters": 35, "altitude_meters": 21, "vertical_accuracy_meters": 4, "precision": "precise"}`
	out := mustOKPair(t)(h.runAs(t, preciseClient, "location_get_current", map[string]any{}))
	if asked != identity.LocationPrecise || out["altitude_meters"] != float64(21) {
		t.Fatalf("precise client asked for %q and got %v", asked, out)
	}

	answer = `{"latitude": 51.5, "longitude": -0.1, "horizontal_accuracy_meters": 5000, "altitude_meters": 21, "vertical_accuracy_meters": 4, "precision": "approximate"}`
	out = mustOKPair(t)(h.runAs(t, approximateClient, "location_get_current", map[string]any{}))
	if asked != identity.LocationApproximate || out["precision"] != "approximate" || out["altitude_meters"] != nil || out["vertical_accuracy_meters"] != nil {
		t.Fatalf("approximate client asked for %q and got %v", asked, out)
	}

	for name, fix := range map[string]string{
		"precise answer": `{"latitude": 51.50123, "longitude": -0.12345, "horizontal_accuracy_meters": 35, "precision": "precise"}`,
		"too accurate":   `{"latitude": 51.50123, "longitude": -0.12345, "horizontal_accuracy_meters": 35, "precision": "approximate"}`,
		"no precision":   `{"latitude": 51.50123, "longitude": -0.12345, "horizontal_accuracy_meters": 5000}`,
		"no accuracy":    `{"latitude": 51.50123, "longitude": -0.12345, "precision": "approximate"}`,
	} {
		answer = fix
		out, err := h.runAs(t, approximateClient, "location_get_current", map[string]any{})
		if err == nil || err.Code != tools.CodeInternal || out != nil {
			t.Errorf("%s: got %v, %v; want the location refused", name, out, err)
		}
	}
	answer = `{"latitude": 51.5, "longitude": -0.1, "horizontal_accuracy_meters": 5000, "precision": "approximate"}`
	_, err := h.runAs(t, preciseClient, "location_get_current", map[string]any{})
	wantCode(t, err, tools.CodeInternal)
}

func TestLocationWithoutTheApp(t *testing.T) {
	h := newHarness(t, nil)
	_, client := h.addClient(t, "Location", identity.Location)
	_, err := h.runAs(t, client, "location_get_current", map[string]any{})
	wantCode(t, err, tools.CodeAppNotRunning)
}

func TestMapsTripValidationAndForwarding(t *testing.T) {
	h := newHarness(t, nil)
	coords := map[string]any{"latitude": 37.33, "longitude": -122.01}
	for name, args := range map[string]map[string]any{
		"both address and coordinates": {"origin": map[string]any{"address": "A", "coordinates": coords}, "destination": map[string]any{"address": "B"}},
		"empty origin":                 {"origin": map[string]any{}, "destination": map[string]any{"address": "B"}},
		"blank address":                {"origin": map[string]any{"address": "  "}, "destination": map[string]any{"address": "B"}},
		"latitude out of range":        {"origin": map[string]any{"coordinates": map[string]any{"latitude": 91, "longitude": 0}}, "destination": map[string]any{"address": "B"}},
		"departure and arrival":        {"origin": map[string]any{"address": "A"}, "destination": map[string]any{"address": "B"}, "departure_time": "2026-03-02T09:00", "arrival_time": "2026-03-02T10:00"},
		"transit has no routes":        {"origin": map[string]any{"address": "A"}, "destination": map[string]any{"address": "B"}, "transport_type": "transit"},
	} {
		_, err := h.run(t, "maps_get_directions", args)
		if err == nil || err.Code != tools.CodeInvalidInput {
			t.Errorf("%s: got %v, want invalid_input", name, err)
		}
	}
	if h.bridge.count() != 0 {
		t.Fatal("an invalid trip reached the native bridge")
	}

	mustOKPair(t)(h.run(t, "maps_get_directions", map[string]any{
		"origin": map[string]any{"address": "1 Ferry Building, San Francisco"}, "destination": map[string]any{"coordinates": coords},
		"departure_time": "2026-03-02T09:00",
	}))
	call := h.bridge.last(t)
	origin, _ := call.params["origin"].(map[string]any)
	destination, _ := call.params["destination"].(map[string]any)
	if call.op != "maps.directions" || origin["address"] != "1 Ferry Building, San Francisco" || destination["latitude"] != 37.33 ||
		call.params["transport_type"] != "automobile" || call.params["departure_time"] != "2026-03-02T09:00:00Z" ||
		call.params["include_route_geometry"] != false || call.params["arrival_time"] != nil {
		t.Fatalf("directions call = %#v", call.params)
	}

	mustOKPair(t)(h.run(t, "maps_get_travel_time", map[string]any{
		"origin": map[string]any{"coordinates": coords}, "destination": map[string]any{"address": "SFO"},
		"transport_type": "transit", "arrival_time": "2026-03-02T10:00:00+01:00",
	}))
	call = h.bridge.last(t)
	if call.op != "maps.travel_time" || call.params["transport_type"] != "transit" || call.params["arrival_time"] != "2026-03-02T10:00:00+01:00" {
		t.Fatalf("travel time call = %#v", call.params)
	}
}

func TestMapsSearchAndNearbyBounds(t *testing.T) {
	h := newHarness(t, nil)
	center := map[string]any{"latitude": 51.5, "longitude": -0.12}
	for name, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"radius without near":     {"maps_search_places", map[string]any{"query": "tea", "radius_meters": 1000}},
		"search radius too large": {"maps_search_places", map[string]any{"query": "tea", "near": center, "radius_meters": 100_001}},
		"search limit too large":  {"maps_search_places", map[string]any{"query": "tea", "limit": 26}},
		"nearby radius too large": {"maps_find_nearby_places", map[string]any{"center": center, "radius_meters": 2001}},
		"unknown category":        {"maps_find_nearby_places", map[string]any{"center": center, "categories": []string{"volcano"}}},
		"longitude out of range":  {"maps_get_address", map[string]any{"coordinates": map[string]any{"latitude": 0, "longitude": 181}}},
	} {
		_, err := h.run(t, c.tool, c.args)
		if err == nil || err.Code != tools.CodeInvalidInput {
			t.Errorf("%s: got %v, want invalid_input", name, err)
		}
	}
	if h.bridge.count() != 0 {
		t.Fatal("invalid input reached the native bridge")
	}

	mustOKPair(t)(h.run(t, "maps_search_places", map[string]any{"query": "tea", "near": center}))
	call := h.bridge.last(t)
	if call.op != "maps.search" || call.params["radius_meters"] != float64(5000) || call.params["limit"] != float64(10) {
		t.Fatalf("search call = %#v", call.params)
	}
	mustOKPair(t)(h.run(t, "maps_find_nearby_places", map[string]any{"center": center, "categories": []string{"cafe", "golf"}}))
	call = h.bridge.last(t)
	categories, _ := call.params["categories"].([]any)
	if call.op != "maps.nearby" || call.params["latitude"] != 51.5 || call.params["radius_meters"] != float64(1000) ||
		call.params["limit"] != float64(10) || len(categories) != 2 {
		t.Fatalf("nearby call = %#v", call.params)
	}
}
