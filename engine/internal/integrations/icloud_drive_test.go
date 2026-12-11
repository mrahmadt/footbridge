package integrations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

type fakeLinks struct {
	principal identity.Principal
	itemID    string
	name      string
}

func (f *fakeLinks) IssueDownloadLink(_ context.Context, principal identity.Principal, itemID, name string) (string, time.Time, error) {
	f.principal, f.itemID, f.name = principal, itemID, name
	return "http://127.0.0.1:1/files/token/" + name, time.Date(2026, 3, 2, 10, 10, 0, 0, time.UTC), nil
}

func TestICloudDriveDownloadLinkHidesLocalPathAndNeedsFolders(t *testing.T) {
	links := &fakeLinks{}
	h := newHarness(t, func(d *Deps) { d.DownloadLinks = links })
	h.bridge.respond = func(op string, params map[string]any) (any, error) {
		return map[string]any{"path": "/drive/work/big.mov", "name": "big.mov", "size_bytes": 50_000_000, "mime_type": "video/quicktime"}, nil
	}
	if err := h.store.SetICloudDriveFolders(h.clientID, []string{"/drive/work"}); err != nil {
		t.Fatal(err)
	}

	out, err := h.run(t, "icloud_drive_get_download_link", map[string]any{"item_id": "opaque-id"})
	mustOK(t, out, err)
	call := h.bridge.last(t)
	if call.op != "icloud_drive.resolve" || call.params["item_id"] != "opaque-id" || call.params["max_bytes"] != float64(MaxDownloadLinkBytes) {
		t.Fatalf("native call = %#v", call)
	}
	if roots, ok := call.params["allowed_roots"].([]any); !ok || len(roots) != 1 || roots[0] != "/drive/work" {
		t.Fatalf("allowed_roots = %#v", call.params["allowed_roots"])
	}
	encoded, _ := json.Marshal(out)
	if strings.Contains(string(encoded), "/drive/work") {
		t.Fatalf("result exposes the local path: %s", encoded)
	}
	if out["url"] != "http://127.0.0.1:1/files/token/big.mov" || out["single_use"] != true || out["size_bytes"] != float64(50_000_000) {
		t.Fatalf("result = %v", out)
	}
	if links.principal.ClientID != h.clientID || links.itemID != "opaque-id" || links.name != "big.mov" {
		t.Fatalf("link issued for %+v", links)
	}

	_, noFolders := h.addClient(t, "No folders", identity.ICloudDrive)
	_, err = h.runAs(t, noFolders, "icloud_drive_get_download_link", map[string]any{"item_id": "opaque-id"})
	wantCode(t, err, tools.CodeSourceUnavailable)
	if h.bridge.count() != 1 {
		t.Fatal("a client without folders reached the native bridge")
	}
}

type fakeUploadLinks struct {
	target    UploadTarget
	principal identity.Principal
}

func (f *fakeUploadLinks) IssueUploadLink(_ context.Context, principal identity.Principal, target UploadTarget) (string, time.Time, error) {
	f.principal, f.target = principal, target
	return "http://127.0.0.1:1/uploads/token/" + target.Name, time.Date(2026, 3, 2, 10, 10, 0, 0, time.UTC), nil
}

var iCloudDriveWriteCalls = []struct {
	tool string
	op   string
	args map[string]any
}{
	{"icloud_drive_create_folder", "icloud_drive.create_folder", map[string]any{"parent_id": "p", "name": "Reports"}},
	{"icloud_drive_create_file", "icloud_drive.create_file", map[string]any{"parent_id": "p", "name": "a.txt", "text": "hello"}},
	{"icloud_drive_upload_file", "icloud_drive.create_file", map[string]any{"parent_id": "p", "name": "a.bin", "content_base64": "AAEC"}},
	{"icloud_drive_rename_item", "icloud_drive.rename", map[string]any{"item_id": "i", "new_name": "b.txt"}},
	{"icloud_drive_move_item", "icloud_drive.move", map[string]any{"item_id": "i", "destination_folder_id": "d"}},
	{"icloud_drive_copy_item", "icloud_drive.copy", map[string]any{"item_id": "i", "destination_folder_id": "d", "on_conflict": "keep_both"}},
	{"icloud_drive_trash_item", "icloud_drive.trash", map[string]any{"item_id": "i"}},
}

func TestICloudDriveChangesNeedAllowChangesAndFolders(t *testing.T) {
	links := &fakeUploadLinks{}
	h := newHarness(t, func(d *Deps) { d.UploadLinks = links })
	if err := h.store.SetICloudDriveFolders(h.clientID, []string{"/drive/work"}); err != nil {
		t.Fatal(err)
	}
	// Read access alone never reaches the native bridge for a change.
	for _, c := range iCloudDriveWriteCalls {
		_, err := h.run(t, c.tool, c.args)
		wantCode(t, err, tools.CodeReadOnly)
	}
	_, err := h.run(t, "icloud_drive_get_upload_link", map[string]any{"parent_id": "p", "name": "big.mov"})
	wantCode(t, err, tools.CodeReadOnly)
	if h.bridge.count() != 0 {
		t.Fatalf("a read-only client reached the native bridge %d times", h.bridge.count())
	}

	if err := h.store.SetICloudDriveWrite(h.clientID, true); err != nil {
		t.Fatal(err)
	}
	for _, c := range iCloudDriveWriteCalls {
		out, err := h.run(t, c.tool, c.args)
		mustOK(t, out, err)
		call := h.bridge.last(t)
		if call.op != c.op {
			t.Fatalf("%s called %s, want %s", c.tool, call.op, c.op)
		}
		if roots, ok := call.params["allowed_roots"].([]any); !ok || len(roots) != 1 || roots[0] != "/drive/work" {
			t.Fatalf("%s allowed_roots = %#v", c.tool, call.params["allowed_roots"])
		}
		if !call.opts.NonIdempotent {
			t.Fatalf("%s must not be retried after an unknown outcome", c.tool)
		}
	}
	upload := h.bridge.calls[2]
	if upload.params["base64"] != "AAEC" || upload.params["parent_id"] != "p" {
		t.Fatalf("upload params = %#v", upload.params)
	}
	copyCall := h.bridge.calls[5]
	if copyCall.params["destination_id"] != "d" || copyCall.params["on_conflict"] != "keep_both" {
		t.Fatalf("copy params = %#v", copyCall.params)
	}

	otherID, noFolders := h.addClient(t, "Writer without folders", identity.ICloudDrive)
	if err := h.store.SetICloudDriveWrite(otherID, true); err != nil {
		t.Fatal(err)
	}
	before := h.bridge.count()
	_, err = h.runAs(t, noFolders, "icloud_drive_create_folder", map[string]any{"parent_id": "p", "name": "x"})
	wantCode(t, err, tools.CodeSourceUnavailable)
	if h.bridge.count() != before {
		t.Fatal("a client without folders reached the native bridge")
	}
}

func TestICloudDriveUploadLinkChecksDestinationFirst(t *testing.T) {
	links := &fakeUploadLinks{}
	h := newHarness(t, func(d *Deps) { d.UploadLinks = links })
	if err := h.store.SetICloudDriveFolders(h.clientID, []string{"/drive/work"}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetICloudDriveWrite(h.clientID, true); err != nil {
		t.Fatal(err)
	}

	out, err := h.run(t, "icloud_drive_get_upload_link", map[string]any{"parent_id": "p", "name": "big.mov", "on_conflict": "keep_both"})
	mustOK(t, out, err)
	if call := h.bridge.last(t); call.op != "icloud_drive.check_destination" || call.params["name"] != "big.mov" {
		t.Fatalf("native call = %#v", call)
	}
	if out["url"] != "http://127.0.0.1:1/uploads/token/big.mov" || out["method"] != "PUT" || out["single_use"] != true || out["max_bytes"] != float64(MaxUploadLinkBytes) {
		t.Fatalf("result = %v", out)
	}
	if links.principal.ClientID != h.clientID || links.target != (UploadTarget{ParentID: "p", Name: "big.mov", OnConflict: "keep_both"}) {
		t.Fatalf("link issued for %+v / %+v", links.principal, links.target)
	}

	h.bridge.respond = func(string, map[string]any) (any, error) {
		return nil, &tools.Error{Code: tools.CodeConflict, Message: "an item named \"big.mov\" already exists in that folder"}
	}
	links.target = UploadTarget{}
	_, err = h.run(t, "icloud_drive_get_upload_link", map[string]any{"parent_id": "p", "name": "big.mov"})
	wantCode(t, err, tools.CodeConflict)
	if links.target != (UploadTarget{}) {
		t.Fatal("a link was issued for a destination that was refused")
	}
}

func TestICloudDriveInlineWritesAreBounded(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.store.SetICloudDriveFolders(h.clientID, []string{"/drive/work"}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetICloudDriveWrite(h.clientID, true); err != nil {
		t.Fatal(err)
	}
	_, err := h.run(t, "icloud_drive_create_file", map[string]any{"parent_id": "p", "name": "big.txt", "text": strings.Repeat("x", MaxInlineWriteBytes+1)})
	wantCode(t, err, tools.CodeInvalidInput)
	_, err = h.run(t, "icloud_drive_upload_file", map[string]any{"parent_id": "p", "name": "big.bin", "content_base64": strings.Repeat("A", MaxInlineWriteBytes*2)})
	wantCode(t, err, tools.CodeInvalidInput)
	_, err = h.run(t, "icloud_drive_rename_item", map[string]any{"item_id": "i", "new_name": "x", "on_conflict": "replace"})
	wantCode(t, err, tools.CodeInvalidInput)
	if h.bridge.count() != 0 {
		t.Fatal("an invalid change reached the native bridge")
	}
}
