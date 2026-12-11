import Foundation
import PDFKit
import UniformTypeIdentifiers

public enum NotesOps {
    static let common = """
    const app = Application("Notes");
    function iso(d) { try { return d ? d.toISOString() : null; } catch (e) { return null; } }
    function fail(code, message) { return {__error: {code: code, message: message}}; }
    function isTrash(name) { return /^(recently deleted)$/i.test(name || ""); }
    // Folder specifiers that resolved during the walk, keyed by folder ID.
    const folderRefs = {};
    // An account's folder element can list nested folders as well as top-level
    // ones, so each folder is visited once and its parent is the deepest folder
    // that lists it as a child.
    function accountFolders(accountRef, account, out) {
      const info = {}, order = [], parents = {};
      function add(id, name, shared, ref) {
        if (info[id]) return;
        info[id] = {name: name, shared: shared === true};
        folderRefs[id] = ref;
        order.push(id);
      }
      const top = accountRef.folders;
      const ids = top.id();
      if (ids.length) {
        const names = top.name(), shared = top.shared();
        for (let i = 0; i < ids.length; i++) add(ids[i], names[i], shared[i], top.byId(ids[i]));
      }
      for (let k = 0; k < order.length; k++) {
        const id = order[k];
        let sub, subIds;
        try { sub = folderRefs[id].folders; subIds = sub.id(); } catch (e) { continue; }
        if (!subIds.length) continue;
        const subNames = sub.name(), subShared = sub.shared();
        for (let i = 0; i < subIds.length; i++) {
          (parents[subIds[i]] = parents[subIds[i]] || []).push(id);
          add(subIds[i], subNames[i], subShared[i], sub.byId(subIds[i]));
        }
      }
      const depthMemo = {};
      function depth(id) {
        if (depthMemo[id] !== undefined) return depthMemo[id];
        depthMemo[id] = 0;
        let d = 0;
        for (const p of parents[id] || []) d = Math.max(d, depth(p) + 1);
        return (depthMemo[id] = d);
      }
      for (const id of order) {
        let parent = null;
        for (const p of parents[id] || []) if (parent === null || depth(p) > depth(parent)) parent = p;
        out.push({id: id, name: info[id].name, account_id: account.id, account: account.name, parent_id: parent,
                  shared: info[id].shared, is_recently_deleted: isTrash(info[id].name)});
      }
    }
    function allFolders(accountId) {
      const out = [];
      const accounts = app.accounts;
      const ids = accounts.id(), names = accounts.name();
      for (let i = 0; i < ids.length; i++) {
        if (accountId && ids[i] !== accountId) continue;
        accountFolders(accounts.byId(ids[i]), {id: ids[i], name: names[i]}, out);
      }
      return out;
    }
    function noteRef(id) {
      const n = app.notes.byId(id);
      try { n.id(); } catch (e) { return null; }
      return n;
    }
    function folderOf(n) { try { const c = n.container(); return {id: c.id(), name: c.name()}; } catch (e) { return {id: null, name: null}; } }
    """

    static let accountsScript = common + """
    function main(input) {
      const a = app.accounts;
      const ids = a.id(), names = a.name();
      const out = [];
      for (let i = 0; i < ids.length; i++) {
        let def = null;
        try { def = a.byId(ids[i]).defaultFolder.id(); } catch (e) {}
        out.push({id: ids[i], name: names[i], default_folder_id: def});
      }
      let defaultAccount = null;
      try { defaultAccount = app.defaultAccount.id(); } catch (e) {}
      return {items: out, default_account_id: defaultAccount};
    }
    """

    static let foldersScript = common + """
    function main(input) { return {items: allFolders(input.account_id || null)}; }
    """

    static let searchScript = common + """
    function main(input) {
      const folders = allFolders(input.account_id || null).filter(f => {
        if (input.folder_id) return f.id === input.folder_id;
        return input.include_recently_deleted || !f.is_recently_deleted;
      });
      if (input.folder_id && folders.length === 0) return fail("not_found", "folder was not found");
      const q = input.query || "";
      let rows = [];
      const seen = {};
      const unreadable = [];
      for (const f of folders) {
        let ids, names, mods, created, locked, shared;
        try {
          let notes = folderRefs[f.id].notes;
          if (q) notes = notes.whose({_or: [{name: {_contains: q}}, {plaintext: {_contains: q}}]});
          ids = notes.id();
          if (ids.length === 0) continue;
          names = notes.name(); mods = notes.modificationDate(); created = notes.creationDate(); locked = notes.passwordProtected(); shared = notes.shared();
        } catch (e) {
          unreadable.push(f.id);
          continue;
        }
        for (let i = 0; i < ids.length; i++) {
          if (seen[ids[i]]) continue;
          seen[ids[i]] = true;
          rows.push({note_id: ids[i], title: names[i], folder_id: f.id, folder: f.name, account_id: f.account_id, account: f.account,
                     modified: iso(mods[i]), created: iso(created[i]), password_protected: locked[i] === true, shared: shared[i] === true, is_recently_deleted: f.is_recently_deleted});
        }
        if (rows.length > 20000) break;
      }
      if (input.folder_id && unreadable.length) return fail("app_unavailable", "Notes could not read this folder");
      rows.sort((a, b) => (b.modified || "").localeCompare(a.modified || "") || a.note_id.localeCompare(b.note_id));
      const page = rows.slice(input.offset, input.offset + input.limit);
      for (const r of page) {
        if (r.password_protected) { r.snippet = null; continue; }
        try { r.snippet = (app.notes.byId(r.note_id).plaintext() || "").slice(0, input.snippet_length); } catch (e) { r.snippet = null; }
      }
      const result = {items: page, has_more: input.offset + input.limit < rows.length, total: rows.length};
      if (unreadable.length) result.unreadable_folder_ids = unreadable;
      return result;
    }
    """

    static let readScript = common + """
    function main(input) {
      const n = noteRef(input.note_id);
      if (!n) return fail("not_found", "note was not found");
      const locked = n.passwordProtected();
      const f = folderOf(n);
      const out = {note_id: n.id(), title: n.name(), folder_id: f.id, folder: f.name, created: iso(n.creationDate()), modified: iso(n.modificationDate()),
                   password_protected: locked, shared: n.shared(), is_recently_deleted: isTrash(f.name)};
      if (locked) { out.body_html = null; out.plaintext = null; out.attachments = []; return out; }
      out.body_html = n.body();
      out.plaintext = n.plaintext();
      const atts = n.attachments;
      const ids = atts.id(), names = atts.name(), cids = atts.contentIdentifier(), urls = atts.url(), created = atts.creationDate();
      out.attachments = ids.map((id, i) => ({attachment_id: id, name: names[i], content_identifier: cids[i], url: urls[i] || null, created: iso(created[i])}));
      return out;
    }
    """

    static let createScript = common + """
    function main(input) {
      let folder;
      if (input.folder_id) {
        folder = app.folders.byId(input.folder_id);
        try { folder.id(); } catch (e) { return fail("not_found", "folder was not found"); }
      } else if (input.account_id) {
        const a = app.accounts.byId(input.account_id);
        try { folder = a.defaultFolder; folder.id(); } catch (e) { return fail("not_found", "account was not found"); }
      } else {
        folder = app.defaultAccount.defaultFolder;
      }
      const n = app.make({new: "note", at: folder, withProperties: {body: input.html}});
      const f = folderOf(n);
      return {note_id: n.id(), title: n.name(), folder_id: f.id, folder: f.name, modified: iso(n.modificationDate())};
    }
    """

    static let updateScript = common + """
    function main(input) {
      const n = noteRef(input.note_id);
      if (!n) return fail("not_found", "note was not found");
      if (n.passwordProtected()) return fail("unsupported_operation", "locked notes cannot be changed");
      if (n.attachments.length > 0) return fail("unsupported_operation", "notes with attachments cannot be rewritten without losing attachments");
      if (input.expected_modified) {
        const current = iso(n.modificationDate());
        if (current !== input.expected_modified) return fail("conflict", "the note changed since it was read");
      }
      if (input.folder_id) {
        const f = app.folders.byId(input.folder_id);
        try { f.id(); } catch (e) { return fail("not_found", "folder was not found"); }
      }
      if (input.html !== null && input.html !== undefined) n.body = input.html;
      if (input.folder_id) app.move(n, {to: app.folders.byId(input.folder_id)});
      const m = noteRef(input.note_id) || n;
      const f = folderOf(m);
      return {note_id: m.id(), title: m.name(), folder_id: f.id, folder: f.name, modified: iso(m.modificationDate())};
    }
    """

    static let deleteScript = common + """
    function main(input) {
      const n = noteRef(input.note_id);
      if (!n) return fail("not_found", "note was not found");
      const before = folderOf(n);
      if (isTrash(before.name)) return fail("unsupported_operation", "the note is already in Recently Deleted; permanent deletion is not supported");
      const title = n.name();
      // Notes can report an AppleEvent error even though the delete happened, so check where the note is now.
      let failure = null;
      try { app.delete(n); } catch (e) { failure = e; }
      const after = noteRef(input.note_id);
      const f = after ? folderOf(after) : {id: null, name: null};
      if (failure && after && !isTrash(f.name)) throw failure;
      return {note_id: input.note_id, title: title, previous_folder_id: before.id, now_in_folder_id: f.id, now_in_folder: f.name, recoverable: !!after};
    }
    """

    static let restoreScript = common + """
    function main(input) {
      const n = noteRef(input.note_id);
      if (!n) return fail("not_found", "note was not found; it may have been permanently removed");
      const current = folderOf(n);
      let target;
      if (input.folder_id) {
        target = app.folders.byId(input.folder_id);
        try { target.id(); } catch (e) { return fail("not_found", "folder was not found"); }
      } else {
        let account = null;
        try { account = current.id ? app.folders.byId(current.id).container() : null; account && account.id(); } catch (e) { account = null; }
        try { target = account ? account.defaultFolder : app.defaultAccount.defaultFolder; target.id(); } catch (e) { target = app.defaultAccount.defaultFolder; }
      }
      let failure = null;
      try { app.move(n, {to: target}); } catch (e) { failure = e; }
      const m = noteRef(input.note_id);
      if (!m) return fail("outcome_unknown", "the note could not be located after restoring");
      const f = folderOf(m);
      if (failure && isTrash(f.name)) throw failure;
      return {note_id: m.id(), title: m.name(), folder_id: f.id, folder: f.name, restored: !isTrash(f.name)};
    }
    """

    static let openScript = common + """
    function main(input) {
      const n = noteRef(input.note_id);
      if (!n) return fail("not_found", "note was not found");
      app.show(n);
      app.activate();
      return {opened: true};
    }
    """

    static let saveAttachmentScript = common + """
    function main(input) {
      const n = noteRef(input.note_id);
      if (!n) return fail("not_found", "note was not found");
      if (n.passwordProtected()) return fail("unsupported_operation", "attachments of locked notes are not available");
      const atts = n.attachments.whose({id: input.attachment_id})();
      if (atts.length === 0) return fail("not_found", "attachment was not found");
      const a = atts[0];
      const url = a.url();
      if (url) return {name: a.name(), url: url};
      app.save(a, {in: Path(input.path)});
      return {name: a.name()};
    }
    """

    static func run(_ script: String, _ params: JSONObject, timeout: TimeInterval = 60) throws -> [String: Any] {
        guard let result = try Scripting.run(script, params: params, timeout: timeout, app: "Notes") as? [String: Any] else {
            throw BridgeError("app_unavailable", "Notes returned an unexpected result")
        }
        return result
    }

    public static func listAccounts(_ p: Params) throws -> Any? { try run(accountsScript, [:]) }

    public static func listFolders(_ p: Params) throws -> Any? { try run(foldersScript, ["account_id": try p.string("account_id")]) }

    public static func search(_ p: Params) throws -> Any? {
        let (offset, limit) = try p.page()
        let query = try p.string("query")?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard query.count <= 256 else { throw BridgeError.invalid("query is too long") }
        return try run(searchScript, [
            "query": query, "folder_id": try p.string("folder_id"), "account_id": try p.string("account_id"),
            "include_recently_deleted": try p.bool("include_recently_deleted") ?? false,
            "offset": offset, "limit": limit, "snippet_length": 240,
        ], timeout: 120)
    }

    public static func read(_ p: Params) throws -> Any? {
        var note = try run(readScript, ["note_id": try p.requiredString("note_id")])
        if let html = note["body_html"] as? String, html.utf8.count > 4_000_000 {
            note["body_html"] = nil
            note["body_omitted"] = "the note body exceeds 4 MB"
        }
        return ["note": note] as JSONObject
    }

    public static func create(_ p: Params) throws -> Any? {
        let html = try p.requiredString("html")
        guard html.utf8.count <= 2_000_000 else { throw BridgeError.invalid("the note body is too large") }
        return ["note": try run(createScript, ["html": html, "folder_id": try p.string("folder_id"), "account_id": try p.string("account_id")])] as JSONObject
    }

    public static func update(_ p: Params) throws -> Any? {
        let html = try p.string("html")
        if let html { guard html.utf8.count <= 2_000_000 else { throw BridgeError.invalid("the note body is too large") } }
        return ["note": try run(updateScript, [
            "note_id": try p.requiredString("note_id"), "html": html,
            "folder_id": try p.string("folder_id"), "expected_modified": try p.string("expected_modified"),
        ])] as JSONObject
    }

    public static func delete(_ p: Params) throws -> Any? {
        ["deleted": try run(deleteScript, ["note_id": try p.requiredString("note_id")])] as JSONObject
    }

    public static func restore(_ p: Params) throws -> Any? {
        ["note": try run(restoreScript, ["note_id": try p.requiredString("note_id"), "folder_id": try p.string("folder_id")])] as JSONObject
    }

    public static func open(_ p: Params) throws -> Any? {
        try run(openScript, ["note_id": try p.requiredString("note_id")], timeout: 20)
    }

    public static func getAttachment(_ p: Params) throws -> Any? {
        let fm = FileManager.default
        let dir = fm.temporaryDirectory.appendingPathComponent("footbridge-note-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(at: dir, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        defer { try? fm.removeItem(at: dir) }
        let target = dir.appendingPathComponent("attachment")
        let meta = try run(saveAttachmentScript, [
            "note_id": try p.requiredString("note_id"), "attachment_id": try p.requiredString("attachment_id"), "path": target.path,
        ])
        let name = meta["name"] as? String
        if let url = meta["url"] as? String { return ["name": name, "kind": "url", "url": url] as JSONObject }
        let file = (try? fm.contentsOfDirectory(at: dir, includingPropertiesForKeys: nil))?.first
        guard let file else { throw BridgeError("unsupported_operation", "Notes did not export this attachment") }
        return try Attachments.describe(file: file, name: name, maxBytes: try p.int("max_bytes") ?? 10_000_000)
    }
}

/// Converts an exported file into a bounded, client-safe representation.
/// Local paths are never returned.
public enum Attachments {
    public static func describe(file: URL, name: String?, maxBytes: Int) throws -> JSONObject {
        var isDir: ObjCBool = false
        FileManager.default.fileExists(atPath: file.path, isDirectory: &isDir)
        guard !isDir.boolValue else { return ["name": name, "kind": "unsupported", "reason": "package attachments are not supported"] }
        let size = (try? file.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0
        let ext = (name as NSString?)?.pathExtension.nilIfEmpty ?? file.pathExtension
        let type = UTType(filenameExtension: ext) ?? .data
        let mime = type.preferredMIMEType ?? "application/octet-stream"
        var out: JSONObject = ["name": name, "mime_type": mime, "size_bytes": size]
        if size > maxBytes {
            out["kind"] = "unsupported"
            out["reason"] = "attachment exceeds the \(maxBytes / 1_000_000) MB limit"
            return out
        }
        if type.conforms(to: .image) {
            InlineImage.describe(try Data(contentsOf: file), mime: mime, into: &out)
        } else if type.conforms(to: .pdf) {
            guard let doc = PDFDocument(url: file) else { out["kind"] = "unsupported"; out["reason"] = "the PDF could not be read"; return out }
            let (text, truncated) = bounded(doc.string ?? "", 500_000)
            out["kind"] = "text"
            out["text"] = text
            out["truncated"] = truncated
            out["page_count"] = doc.pageCount
        } else if type.conforms(to: .text) || type.conforms(to: .json) || type.conforms(to: .xml) || type.conforms(to: .commaSeparatedText) {
            let data = try Data(contentsOf: file)
            guard let s = String(data: data, encoding: .utf8) ?? String(data: data, encoding: .isoLatin1) else {
                out["kind"] = "unsupported"; out["reason"] = "the text encoding is not supported"; return out
            }
            let (text, truncated) = bounded(s, 500_000)
            out["kind"] = "text"
            out["text"] = text
            out["truncated"] = truncated
        } else {
            out["kind"] = "unsupported"
            out["reason"] = "this attachment type is not supported"
        }
        return out
    }
}
