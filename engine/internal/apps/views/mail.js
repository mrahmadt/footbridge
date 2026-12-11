"use strict";
(() => {
  const y = footbridge;
  const { h } = y;

  const who = (p) => (p && (p.name || p.address)) || "Unknown sender";
  const addresses = (list) => (list || [])
    .filter(Boolean)
    .map((p) => (p.name && p.address ? p.name + " <" + p.address + ">" : p.address || p.name || ""))
    .filter(Boolean)
    .join(", ");
  const fact = (label, value) => (value ? [h("dt", {}, label), h("dd", {}, value)] : null);

  function render(data) {
    const items = Array.isArray(data.items) ? data.items : [];
    const thread = !!data.conversation_id;
    if (!items.length) {
      y.state("empty", thread ? "This conversation has no messages" : "No messages matched",
        thread ? "The messages may have been moved or deleted." : "Try a broader search, another mailbox, or a longer date range.");
      return;
    }
    const aside = h("span", { class: "aside" });
    const updateCount = () => {
      const unread = items.filter((m) => m.read === false).length;
      aside.textContent = [
        thread ? y.plural(items.length, "message") : "",
        unread ? unread + " unread" : "",
        data.next_cursor ? "more available" : "",
      ].filter(Boolean).join(" · ");
    };
    updateCount();
    const opened = items.length <= 3 && items.every((m) => "body" in m || m.error);
    y.add(y.app, [
      h("header", { class: "bar" }, h("h1", {}, thread ? "Conversation" : y.plural(items.length, "message")), aside),
      h("ul", { class: "list" }, items.map((m) => h("li", {}, message(m, opened, updateCount)))),
    ]);
  }

  function message(m, startOpen, updateCount) {
    const details = h("details", { class: "mail", open: startOpen });
    const unreadLabel = h("span", { class: "visually-hidden" });
    const paint = () => {
      details.classList.toggle("unread", m.read === false);
      unreadLabel.textContent = m.read === false ? "Unread." : "";
    };
    const readChanged = () => { paint(); updateCount(); };
    const summary = h("summary", { class: "row mail-row" },
      h("span", { class: "dot", "aria-hidden": "true" }),
      h("div", { class: "line" },
        h("span", { class: "grow clip sender" }, who(m.from)),
        unreadLabel,
        m.flagged ? h("span", { class: "warn" }, y.icon("flag", "Flagged")) : null,
        m.has_attachments ? h("span", { class: "faint" }, y.icon("clip", "Has attachments")) : null,
        m.deleted ? h("span", { class: "tag" }, "Deleted") : null,
        h("span", { class: "num faint small" }, y.brief(m.date_received || m.date_sent))),
      h("div", { class: "clip subject" }, m.subject || "(No subject)"),
      m.snippet ? h("div", { class: "clamp muted small preview" }, m.snippet) : null);
    const panel = h("div", { class: "panel" });
    y.add(details, [summary, panel]);
    paint();

    let loaded = false;
    const fill = () => { y.clear(panel); y.add(panel, detail(m, readChanged)); };
    details.addEventListener("toggle", () => {
      if (!details.open || loaded) return;
      loaded = true;
      if ("body" in m || m.error || !y.can.callTools()) { fill(); return; }
      y.add(panel, h("p", { class: "note" }, "Loading message…"));
      y.callTool("mail_get_messages", { message_ids: [m.message_id], format: "text", max_body_chars: 20000 })
        .then((res) => {
          const full = Array.isArray(res.items) ? res.items[0] : null;
          if (full) { Object.assign(m, full); readChanged(); }
          fill();
        })
        .catch((err) => {
          loaded = false;
          y.clear(panel);
          y.add(panel, h("p", { class: "inline-error", role: "alert" }, y.describe(err)));
        });
    });
    return details;
  }

  function detail(m, paint) {
    const out = [];
    if (m.error) out.push(h("p", { class: "inline-error" }, y.sentence(m.error.message) || "This message could not be read."));
    out.push(h("dl", { class: "facts" },
      fact("From", addresses([m.from])),
      fact("To", addresses(m.to)),
      fact("Cc", addresses(m.cc)),
      fact("Date", y.full(m.date_received || m.date_sent)),
      fact("Mailbox", m.mailbox)));
    if (typeof m.body === "string") {
      const text = m.format === "html" ? y.htmlText(m.body) : m.body;
      out.push(h("pre", { class: "body" }, text.trim() || "(This message has no text.)"));
      if (m.truncated) out.push(h("p", { class: "note" }, "Showing the beginning of this message. Open it in Mail to read the rest."));
    } else if ("body" in m && !m.error) {
      out.push(h("p", { class: "note" }, "This message's body isn't on this Mac yet. Mail may still be downloading it."));
    } else if (!y.can.callTools()) {
      out.push(h("p", { class: "note" }, "Ask to read this message to see its contents."));
    }
    const files = Array.isArray(m.attachments)
      ? m.attachments.filter((a) => !a.inline).map((a) => [a.name || "Attachment", a.size_bytes ? y.bytes(a.size_bytes) : ""])
      : (m.attachment_names || []).map((name) => [name, ""]);
    if (files.length) {
      out.push(h("ul", { class: "files", "aria-label": "Attachments" },
        files.map(([name, size]) => h("li", { class: "tag" }, y.icon("clip"), h("span", { class: "clip" }, name), size ? h("span", { class: "faint num" }, size) : null))));
    }
    out.push(actions(m, paint));
    return out;
  }

  function actions(m, paint) {
    if (!y.can.callTools() || typeof m.message_id !== "number") return null;
    const open = y.button("Open in Mail", "open", async () => {
      await y.callTool("mail_open_message", { message_id: m.message_id });
      y.announce("Opened in Mail");
    });
    const label = () => (m.read === false ? "Mark as read" : "Mark as unread");
    const toggle = y.button(label(), "envelope", async (btn) => {
      const next = m.read === false;
      const res = await y.callTool("mail_update_read_state", { message_ids: [m.message_id], read: next });
      const item = Array.isArray(res.items) && res.items.find((i) => i && i.message_id === m.message_id);
      if (!item || item.status !== "ok") {
        throw new Error(item && item.status === "not_found" ? "This message could not be found in Mail." : "Mail did not confirm the read state change.");
      }
      m.read = next;
      btn.lastChild.textContent = label();
      paint();
      y.announce(next ? "Marked as read" : "Marked as unread");
      y.tellModel("Marked Mail message " + m.message_id + (next ? " as read." : " as unread."));
    });
    return h("div", { class: "actions" }, open.button, toggle.button, open.error, toggle.error);
  }

  y.start({
    name: "Mail",
    waiting: () => "Fetching mail",
    failed: "Mail couldn't complete this request",
    render,
  });
})();
