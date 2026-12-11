package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

func nextLocationRequest(t *testing.T, control *controlClient, precision identity.LocationPrecision) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case event := <-control.events:
			if event["event"] != locationRequestEvent {
				continue
			}
			data, _ := event["data"].(map[string]any)
			id, _ := data["id"].(string)
			if id == "" || data["precision"] != string(precision) {
				t.Fatalf("location request without an id: %v", event)
			}
			return id
		case <-deadline:
			t.Fatal("no location request was sent to the app")
			return ""
		}
	}
}

func TestLocationIsAnsweredByTheApp(t *testing.T) {
	d, control := startDaemon(t, supportDir(t), &countingBridge{})
	control.mustCall("status", nil) // The control channel is now serving.
	type answer struct {
		result map[string]json.RawMessage
		err    error
	}
	ask := func() chan answer {
		done := make(chan answer, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, err := d.currentLocation(ctx, identity.LocationApproximate)
			done <- answer{result, err}
		}()
		return done
	}

	done := ask()
	id := nextLocationRequest(t, control, identity.LocationApproximate)
	if _, failure := control.call(locationResultOp, map[string]any{"id": id}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("an answer without a result or error was accepted: %v", failure)
	}
	control.mustCall(locationResultOp, map[string]any{"id": id, "result": map[string]any{"latitude": 51.5, "longitude": -0.12}})
	got := <-done
	if got.err != nil || string(got.result["latitude"]) != "51.5" {
		t.Fatalf("location = %v, %v", got.result, got.err)
	}
	if _, failure := control.call(locationResultOp, map[string]any{"id": id, "result": map[string]any{}}); failure == nil || failure["code"] != "not_found" {
		t.Fatalf("a late answer was accepted: %v", failure)
	}

	for code, want := range map[string]tools.Code{"permission_denied": tools.CodePermissionDenied, "made_up": tools.CodeInternal} {
		done = ask()
		id = nextLocationRequest(t, control, identity.LocationApproximate)
		control.mustCall(locationResultOp, map[string]any{"id": id, "error": map[string]any{"code": code, "message": "Location access is denied."}})
		got = <-done
		if tools.AsError(got.err).Code != want {
			t.Fatalf("app error %s became %v, want %s", code, got.err, want)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := d.currentLocation(ctx, identity.LocationPrecise); tools.AsError(err).Code != tools.CodeTimeout {
		t.Fatalf("an unanswered request returned %v", err)
	}
}

func TestLocationWithoutAnAppConnection(t *testing.T) {
	d, err := Open(Options{SupportDir: supportDir(t), Bridge: &countingBridge{}, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.currentLocation(context.Background(), identity.LocationPrecise); tools.AsError(err).Code != tools.CodeAppNotRunning {
		t.Fatalf("location without the app returned %v", err)
	}
}

func TestLocationPrecisionControlOps(t *testing.T) {
	_, control := startDaemon(t, supportDir(t), &countingBridge{})
	created := control.mustCall("clients.create", map[string]any{"name": "Approximate", "grants": []string{"location"}, "location_precision": "approximate"})
	client, _ := created["client"].(map[string]any)
	if client["location_precision"] != "approximate" {
		t.Fatalf("created client = %v", client)
	}
	plain := control.mustCall("clients.create", map[string]any{"name": "Default", "grants": []string{"location"}})
	if client, _ := plain["client"].(map[string]any); client["location_precision"] != nil {
		t.Fatalf("a default client stores a precision: %v", client)
	}
	if _, failure := control.call("clients.create", map[string]any{"name": "Bad", "location_precision": "city"}); failure == nil || failure["code"] != "invalid" {
		t.Fatalf("an unknown precision was accepted: %v", failure)
	}

	id := client["id"]
	updated := control.mustCall("clients.location_precision", map[string]any{"id": id, "precision": "precise"})
	if updated["location_precision"] != "precise" {
		t.Fatalf("updated client = %v", updated)
	}
	for _, bad := range []map[string]any{{"id": id, "precision": ""}, {"id": id, "precision": "exact"}} {
		if _, failure := control.call("clients.location_precision", bad); failure == nil || failure["code"] != "invalid" {
			t.Fatalf("%v was accepted: %v", bad, failure)
		}
	}
	if _, failure := control.call("clients.location_precision", map[string]any{"id": "missing", "precision": "approximate"}); failure == nil || failure["code"] != "not_found" {
		t.Fatalf("an unknown client was accepted: %v", failure)
	}
}
