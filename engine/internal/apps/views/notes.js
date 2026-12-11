"use strict";
(() => {
  const y = footbridge;
  const { h } = y;

  const place = (n) => [n.folder, n.account].filter(Boolean).join(" · ");

  function text(note) {
    if (typeof note.content !== "string") return null;
    return note.format === "html" ? y.htmlText(note.content) : note.content;
  }

  function render(data) {
    if (data.note) {
      single(data.note, data.created);
      return;
    }
    const items = Array.isArray(data.items) ? data.items : [];
    if (!items.length) {
      y.state("empty", "No notes matched", "Try different words, another folder, or a different account.");
      return;
    }
    const aside = data.next_cursor ? "more available" : "";
    y.add(y.app, [
      h("header", { class: "bar" }, h("h1", {}, y.plural(items.length, "note")), h("span", { class: "aside" }, aside)),
      h("ul", { class: "list" }, items.map((n) => h("li", {}, row(n)))),
    ]);
  }

  function badges(n) {
    return [
      n.password_protected ? h("span", { class: "faint" }, y.icon("lock", "Locked")) : null,
      n.is_recently_deleted ? h("span", { class: "tag" }, y.icon("trash"), "Recently Deleted") : null,
      n.shared ? h("span", { class: "tag" }, "Shared") : null,
    ];
  }

  function row(n) {
    const summary = h("summary", { class: "row" },
      h("div", { class: "line" },
        h("span", { class: "grow clip strong" }, n.title || "(Untitled note)"),
        badges(n),
        h("span", { class: "num faint small" }, y.brief(n.modified))),
      place(n) ? h("div", { class: "clip faint small" }, place(n)) : null,
      n.snippet ? h("div", { class: "clamp muted small preview" }, n.snippet) : null);
    const panel = h("div", { class: "panel" });
    const details = h("details", {}, summary, panel);
    let loaded = false;
    details.addEventListener("toggle", () => {
      if (!details.open || loaded) return;
      loaded = true;
      if (n.password_protected || !y.can.callTools()) {
        y.add(panel, content(n));
        return;
      }
      y.add(panel, h("p", { class: "note" }, "Loading note…"));
      read(n.note_id).then((note) => {
        y.clear(panel);
        y.add(panel, content(note));
      }).catch((err) => {
        loaded = false;
        y.clear(panel);
        y.add(panel, h("p", { class: "inline-error", role: "alert" }, y.describe(err)));
      });
    });
    return details;
  }

  async function read(noteID) {
    const res = await y.callTool("notes_read_note", { note_id: noteID, format: "text", max_chars: 20000 });
    if (!res || !res.note) throw new Error("Notes returned an unexpected result.");
    return res.note;
  }

  function content(note) {
    const out = [];
    const body = text(note);
    if (note.password_protected) {
      out.push(h("p", { class: "note" }, "This note is locked. Open it in Notes to unlock and read it."));
    } else if (body !== null) {
      out.push(h("pre", { class: "body" }, body.trim() || "(This note is empty.)"));
      if (note.truncated) out.push(h("p", { class: "note" }, "Showing the beginning of this note. Open it in Notes to read the rest."));
    } else if (note.content_unavailable) {
      out.push(h("p", { class: "note" }, "The note's contents aren't available here: " + note.content_unavailable + "."));
    } else if (!y.can.callTools()) {
      out.push(h("p", { class: "note" }, "Ask to read this note to see its contents."));
    }
    const files = Array.isArray(note.attachments) ? note.attachments : [];
    if (files.length) {
      out.push(h("ul", { class: "files", "aria-label": "Attachments" },
        files.map((a) => h("li", { class: "tag" }, y.icon("clip"), h("span", { class: "clip" }, a.name || "Attachment")))));
    }
    out.push(actions(note));
    return out;
  }

  function actions(note) {
    if (!y.can.callTools() || !note.note_id) return null;
    const open = y.button("Open in Notes", "open", async () => {
      await y.callTool("notes_open_note", { note_id: note.note_id });
      y.announce("Opened in Notes");
    });
    return h("div", { class: "actions" }, open.button, open.error);
  }

  function single(note, created) {
    let heading = note.title || "(Untitled note)";
    if (y.toolName() === "notes_write_note") heading = created ? "Note created" : "Note updated";
    const meta = [place(note), note.modified ? "Edited " + y.brief(note.modified) : ""].filter(Boolean).join(" · ");
    const panel = h("div", { class: "panel solo" });
    y.add(y.app, [
      h("header", { class: "bar" }, h("h1", { class: "clip" }, heading), badges(note), h("span", { class: "aside" }, meta)),
      panel,
    ]);
    if (heading !== note.title && note.title) y.add(panel, h("div", { class: "strong note-title" }, note.title));
    const writeResult = typeof note.content !== "string" && !note.content_unavailable && !note.password_protected;
    if (!writeResult || !y.can.callTools()) {
      y.add(panel, content(note));
      return;
    }
    const show = y.button("Show note", null, async (btn) => {
      const full = await read(note.note_id);
      y.clear(panel);
      y.add(panel, [h("div", { class: "strong note-title" }, full.title || ""), content(full)]);
    });
    const open = y.button("Open in Notes", "open", async () => {
      await y.callTool("notes_open_note", { note_id: note.note_id });
      y.announce("Opened in Notes");
    });
    y.add(panel, h("div", { class: "actions" }, open.button, show.button, open.error, show.error));
  }

  y.start({
    name: "Notes",
    waiting: () => "Fetching notes",
    failed: "Notes couldn't complete this request",
    render,
  });
})();
