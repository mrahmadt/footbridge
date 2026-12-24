"use strict";
(() => {
  const y = footbridge;
  const { h } = y;
  const GET_CHAT = "whatsapp_get_chat";
  const ATTACHMENT = "whatsapp_get_attachment";
  const SEND = "whatsapp_send_message";
  const PAGE = 20;
  const SETTINGS = "Footbridge Settings › Integrations › WhatsApp";
  const READING = "Reading here doesn't mark anything as read in WhatsApp.";

  const BLOCKED = {
    read_only_access: "This client has read-only access to WhatsApp, so it can't reply.",
    shortcut_not_set_up: "To reply from here, set up sending in " + SETTINGS + ".",
    duplicate_shortcuts: "To reply from here, keep only one Footbridge WhatsApp Send shortcut in Shortcuts.",
    needs_approval: "To reply from here, send a test message from " + SETTINGS + " and choose Always Allow.",
  };

  // Send errors that mean the message certainly wasn't handed to WhatsApp, so trying again is safe.
  const NOT_SENT = new Set(["rate_limited", "invalid_input", "read_only", "permission_required", "not_found", "source_unavailable", "integration_disabled", "app_disabled"]);

  const KIND_LABEL = {
    image: "Photo", video: "Video", sticker: "Sticker", voice: "Voice message", audio: "Audio",
    document: "Document", contact: "Contact", location: "Location", link: "Link",
  };

  // ---- small helpers -------------------------------------------------------

  function hash(text) {
    let n = 7;
    for (const ch of String(text || "")) n = (n * 31 + ch.codePointAt(0)) >>> 0;
    return n;
  }
  const tone = (key) => "t" + ((hash(key) % 6) + 1);
  const isGroupID = (id) => typeof id === "string" && /@g\.us$/.test(id);
  const chatName = (c) => (c && (c.name || c.phone)) || "Unknown chat";
  const senderName = (m) => (m.sender && (m.sender.name || m.sender.phone)) || "Unknown sender";
  const oneLine = (text) => String(text || "").replace(/\s+/g, " ").trim();

  function initials(name) {
    const text = String(name || "").trim();
    if (!text || /^[+\d\s()-]+$/.test(text)) return "";
    const words = text.replace(/[^\p{L}\p{N}\s]/gu, " ").split(/\s+/).filter(Boolean);
    return words.slice(0, 2).map((w) => Array.from(w)[0].toLocaleUpperCase()).join("");
  }

  function duration(seconds) {
    if (typeof seconds !== "number" || !isFinite(seconds) || seconds < 0) return "";
    const s = Math.round(seconds);
    return Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0");
  }

  function stamp(value, withDay) {
    const when = y.parseWhen(value);
    if (!when) return "";
    if (!withDay || y.dayOffset(when) === 0) return y.time(when);
    return y.brief(value) + ", " + y.time(when);
  }

  function dayKeyOf(value) {
    const when = y.parseWhen(value);
    return when ? y.dayKey(when) : "";
  }

  function dayTitle(value) {
    const when = y.parseWhen(value);
    if (!when) return "";
    const offset = y.dayOffset(when);
    if (offset === 0) return "Today";
    if (offset === -1) return "Yesterday";
    return y.format(when, { weekday: "short", month: "short", day: "numeric", year: "numeric" });
  }

  // The engine's before is exclusive and dates are rounded, so ask from just after the oldest
  // message and drop the ones already shown.
  function justAfter(value) {
    const ms = Date.parse(value);
    return isNaN(ms) ? undefined : new Date(ms + 1000).toISOString();
  }

  function summary(m) {
    if (!m) return "";
    const text = oneLine(m.text);
    if (text) return text;
    if (m.kind === "video" && m.gif) return "GIF";
    if (m.kind === "document" && m.title) return oneLine(m.title);
    return KIND_LABEL[m.kind] || "Message";
  }

  function preview(chat) {
    const m = (Array.isArray(chat.messages) && chat.messages[0]) || chat.latest_message;
    if (!m) return chat.kind === "group" ? "Group" : chat.phone || "";
    let who = "";
    if (m.is_from_me) who = "You: ";
    else if (chat.kind === "group" && m.sender) who = oneLine(senderName(m)).split(" ")[0] + ": ";
    return who + summary(m);
  }

  function highlight(text, query) {
    const q = oneLine(query);
    if (!q || !text) return [text];
    const pattern = new RegExp(q.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "giu");
    const out = [];
    let at = 0;
    for (const match of text.matchAll(pattern)) {
      if (!match[0]) break;
      out.push(text.slice(at, match.index), h("mark", {}, match[0]));
      at = match.index + match[0].length;
    }
    out.push(text.slice(at));
    return out;
  }

  function note(text, kind) {
    return h("p", { class: "wa-note" + (kind ? " " + kind : "") }, kind === "warn" ? y.icon("alert") : null, h("span", {}, text));
  }

  // ---- photos ----------------------------------------------------------------

  // Images load through whatsapp_get_attachment as they scroll into view, three at a time,
  // and each is fetched once for the life of the view.
  const images = new Map();
  const queue = [];
  let running = 0;

  function fetchImage(key, toolArgs) {
    if (!images.has(key)) {
      images.set(key, new Promise((resolve) => {
        queue.push({ toolArgs, resolve });
        pump();
      }));
    }
    return images.get(key);
  }

  function pump() {
    while (running < 3 && queue.length) {
      const job = queue.shift();
      running++;
      y.callToolImage(ATTACHMENT, job.toolArgs)
        .then(job.resolve, () => job.resolve(null))
        .finally(() => { running--; pump(); });
    }
  }

  const loaders = new WeakMap();
  const watcher = typeof IntersectionObserver === "function" ? new IntersectionObserver((entries) => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      watcher.unobserve(entry.target);
      const load = loaders.get(entry.target);
      if (load) load();
    }
  }, { rootMargin: "160px" }) : null;

  function whenVisible(node, load) {
    if (!watcher) { load(); return; }
    loaders.set(node, load);
    watcher.observe(node);
  }

  // shown resolves with a decoded image, or null when the host's policy or the data stops it.
  function shown(uri) {
    return new Promise((resolve) => {
      if (!uri) { resolve(null); return; }
      const img = new Image();
      img.alt = "";
      img.onload = () => resolve(img);
      img.onerror = () => resolve(null);
      img.src = uri;
    });
  }

  function avatar(chat, extra) {
    const group = chat.kind ? chat.kind === "group" : isGroupID(chat.chat_id);
    const letters = group ? "" : initials(chatName(chat));
    const node = h("span", { class: "avatar " + tone(chat.chat_id || chatName(chat)) + (extra ? " " + extra : ""), "aria-hidden": "true" },
      letters || y.icon(group ? "people" : "person"));
    if (chat.has_photo && chat.chat_id && y.can.callTools()) {
      whenVisible(node, () => fetchImage("avatar:" + chat.chat_id, { avatar_of: chat.chat_id }).then(shown).then((img) => {
        if (!img) return;
        y.clear(node);
        node.append(img);
        node.classList.add("photo");
      }));
    }
    return node;
  }

  function picture(m) {
    const label = m.kind === "sticker" ? "Sticker" : m.kind === "video" ? (m.gif ? "GIF" : "Video") : "Photo";
    const slot = h("span", { class: "thumb " + m.kind, role: "img", "aria-label": label }, y.icon(m.kind === "video" ? "play" : "photo"));
    if (!m.message_id || !y.can.callTools()) return slot;
    slot.classList.add("pending");
    whenVisible(slot, () => fetchImage("message:" + m.message_id, { message_id: m.message_id, variant: "thumbnail" }).then(async (uri) => {
      const img = await shown(uri);
      slot.classList.remove("pending");
      if (!img) {
        // No preview on this Mac, or a host that doesn't allow images in views.
        const why = uri ? "can't be shown here" : "not available on this Mac";
        slot.dataset.image = uri ? "blocked" : "missing";
        slot.classList.add("missing");
        slot.setAttribute("aria-label", label + ", " + why);
        slot.append(h("span", { class: "small" }, uri ? "Can't show it here" : "Not on this Mac"));
        return;
      }
      slot.dataset.image = "shown";
      y.clear(slot);
      slot.append(img);
      if (m.kind === "video") slot.append(h("span", { class: "play" }, y.icon("play")));
    }));
    return slot;
  }

  // ---- messages --------------------------------------------------------------

  function chip(iconName, title, detail, onClick) {
    const body = [y.icon(iconName), h("span", { class: "chip-text" }, h("span", { class: "clip", dir: "auto" }, title), detail ? h("span", { class: "faint small clip" }, detail) : null)];
    return onClick
      ? h("button", { class: "wa-chip", type: "button", onclick: onClick }, body)
      : h("span", { class: "wa-chip" }, body);
  }

  function textBlock(text, m, opts, muted) {
    return h("p", { class: "text" + (muted ? " muted" : ""), dir: "auto" },
      highlight(text, opts.query),
      m.text_truncated ? h("span", { class: "faint small" }, " … shortened") : null);
  }

  function content(m, opts) {
    const text = typeof m.text === "string" ? m.text : "";
    const parts = [];
    switch (m.kind) {
      case "image": case "sticker": case "video":
        parts.push(picture(m));
        if (text) parts.push(textBlock(text, m, opts));
        break;
      case "voice":
        parts.push(textBlock(text || "🎤 Voice message", m, opts, m.transcript_status !== "ok"));
        break;
      case "audio":
        parts.push(chip("play", "Audio file", duration(m.duration_seconds)));
        if (text) parts.push(textBlock(text, m, opts));
        break;
      case "document":
        parts.push(chip("doc", m.title || "Document", m.media ? y.bytes(m.media.size_bytes) : ""));
        if (text && text !== m.title) parts.push(textBlock(text, m, opts));
        break;
      case "contact": {
        const c = m.contact || {};
        parts.push(chip("person", c.name || text || "Contact card", Array.isArray(c.phones) ? c.phones[0] : ""));
        break;
      }
      case "location": {
        const place = m.location || {};
        const at = typeof place.latitude === "number" && typeof place.longitude === "number"
          ? place.latitude.toFixed(5) + ", " + place.longitude.toFixed(5) : "";
        const open = at && y.can.openLinks()
          ? () => y.openLink("https://maps.apple.com/?ll=" + place.latitude + "," + place.longitude + (place.name ? "&q=" + encodeURIComponent(place.name) : ""))
          : null;
        parts.push(chip("place", place.name || "Location", at, open));
        if (text && text !== place.name) parts.push(textBlock(text, m, opts));
        break;
      }
      case "link":
        if (m.link_title) parts.push(h("span", { class: "link-title clip", dir: "auto" }, m.link_title));
        parts.push(textBlock(text, m, opts));
        break;
      case "text":
        parts.push(textBlock(text, m, opts));
        break;
      default:
        parts.push(text
          ? textBlock(text, m, opts)
          : h("p", { class: "text muted" }, "Message Footbridge can't show yet. Open WhatsApp to see it."));
    }
    return parts;
  }

  function bubble(m, opts) {
    const node = h("div", { class: "bubble" + (m.is_from_me ? " out" : "") + (m.pending ? " sending" : "") });
    if (opts.senders && !m.is_from_me) {
      node.append(h("span", { class: "who " + tone((m.sender && (m.sender.phone || m.sender.name)) || ""), dir: "auto" }, senderName(m)));
    }
    y.add(node, content(m, opts));
    const meta = [];
    if (m.kind === "voice" && duration(m.duration_seconds)) meta.push("Voice " + duration(m.duration_seconds));
    if (m.kind === "video" && duration(m.duration_seconds)) meta.push((m.gif ? "GIF " : "Video ") + duration(m.duration_seconds));
    if (m.status) meta.push(m.status);
    meta.push(stamp(m.date, opts.withDay));
    node.append(h("span", { class: "meta" + (m.statusTone ? " " + m.statusTone : "") }, meta.filter(Boolean).join(" · ")));
    return node;
  }

  function divider(text, kind) {
    return h("div", { class: "divider" + (kind ? " " + kind : ""), role: "separator" }, h("span", {}, text));
  }

  // ---- sending ---------------------------------------------------------------

  function outcome(result) {
    const reason = result && result.reason;
    switch (result && result.status) {
      case "accepted_locally":
        return result.recorded_locally
          ? { tone: "ok", short: "In WhatsApp on this Mac", title: "Recorded in WhatsApp on this Mac", detail: "WhatsApp accepted the message and saved it in the chat. Footbridge can't confirm delivery." }
          : { tone: "ok", short: "Handed to WhatsApp", title: "Handed to WhatsApp", detail: "WhatsApp on this Mac accepted the message. It isn't in the chat history yet, and Footbridge can't confirm delivery." };
      case "unknown":
        return { tone: "unknown", short: "Not confirmed", title: "Not confirmed",
          detail: (reason === "timeout" ? "Shortcuts didn't finish in time, often because it's waiting for permission. " : "") + "The message may have been sent. Check the chat in WhatsApp before sending it again." };
      default:
        return { tone: "bad", short: "Not sent", title: "Not sent",
          detail: reason === "shortcut_outdated"
            ? "The Footbridge WhatsApp Send shortcut is out of date. Add it again from " + SETTINGS + "."
            : "WhatsApp didn't accept the message." };
    }
  }

  function statusCard(result, extra) {
    const o = outcome(result);
    return h("div", { class: "result r-" + o.tone, role: "status" },
      y.icon(o.tone === "ok" ? "check" : "alert"),
      h("div", {},
        h("strong", {}, o.title),
        h("span", {}, o.detail),
        result && typeof result.warning === "string" ? h("span", {}, result.warning) : null,
        extra || null));
  }

  function replyBox(chat, ctx, onSent) {
    if (chat.kind === "group" && chat.is_member === false) return note("You're not in this group anymore, so you can't reply.", "foot");
    if (!ctx.canSend) return note(BLOCKED[ctx.blocked] || "Replying isn't available for this client.", "foot");
    if (!y.can.callTools()) return note("This app can't send from here. Ask the assistant to send your reply.", "foot");
    const name = chatName(chat);
    const field = h("textarea", { class: "reply", rows: "1", dir: "auto", maxlength: "20000", placeholder: "Reply to " + name, "aria-label": "Reply to " + name });
    const send = h("button", { class: "send", type: "button", "aria-label": "Send to " + name, title: "Send (⌘↩)", disabled: true }, y.icon("send"));
    const error = h("p", { class: "inline-error", role: "alert" });
    let busy = false;
    // Grow with the text up to 120 px, then scroll. The borders count, since sizes include them.
    const fit = () => {
      field.style.height = "auto";
      const full = field.scrollHeight + field.offsetHeight - field.clientHeight;
      field.style.height = Math.min(full, 120) + "px";
      field.style.overflowY = full > 120 ? "auto" : "hidden";
    };
    const sync = () => { send.disabled = busy || !field.value.trim(); };
    field.addEventListener("input", () => { fit(); sync(); });
    field.addEventListener("keydown", (event) => {
      if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
        event.preventDefault();
        go();
      }
    });
    send.addEventListener("click", go);

    async function go() {
      const text = field.value;
      if (busy || !text.trim()) return;
      busy = true;
      sync();
      field.readOnly = true;
      send.setAttribute("aria-busy", "true");
      error.textContent = "";
      try {
        const result = await y.callTool(SEND, { chat_id: chat.chat_id, text });
        const o = outcome(result);
        onSent(text, o);
        if (result.status !== "failed") field.value = "";
        if (result.warning) error.textContent = y.sentence(result.warning);
        y.announce(o.title + ".");
        y.tellModel("Sent a WhatsApp message to " + name + " from the view: " + o.title.toLowerCase() + ".");
      } catch (err) {
        if (!NOT_SENT.has(err.code)) {
          // The shortcut may have run, so the text isn't left ready to send again.
          onSent(text, outcome({ status: "unknown" }));
          field.value = "";
          y.tellModel("Tried to send a WhatsApp message to " + name + " from the view; the outcome is not confirmed.");
        }
        const wait = err.details && err.details.retry_after_seconds;
        error.textContent = err.code === "rate_limited" && wait
          ? "Wait " + y.plural(wait, "second") + " before sending again."
          : y.describe(err);
      } finally {
        busy = false;
        field.readOnly = false;
        send.removeAttribute("aria-busy");
        fit();
        sync();
      }
    }
    return h("div", { class: "composer-wrap" }, h("div", { class: "composer" }, field, send), error);
  }

  // ---- a conversation --------------------------------------------------------

  // conversation shows one chat: a header, the messages oldest first, and the reply box.
  // items arrive newest first, as the tools return them.
  function conversation(chat, items, ctx) {
    const group = chat.kind === "group" || isGroupID(chat.chat_id);
    let messages = (items || []).slice().reverse();
    const ids = new Set(messages.map((m) => m.message_id));
    const unreadFrom = ctx.unread && messages.length ? messages[0].message_id : null;
    const wall = h("div", { class: "wall", role: "log", tabindex: "0", "aria-label": "Messages with " + chatName(chat) });
    const notes = h("div", { class: "pane-notes" });

    function paint() {
      y.clear(wall);
      let day = "";
      for (const m of messages) {
        const key = dayKeyOf(m.date);
        if (key && key !== day) {
          day = key;
          wall.append(divider(dayTitle(m.date)));
        }
        if (unreadFrom && m.message_id === unreadFrom) wall.append(divider(y.plural(ctx.unread, "unread message"), "unread"));
        wall.append(bubble(m, { senders: group }));
      }
      if (!messages.length) wall.append(h("p", { class: "wall-empty" }, ctx.empty || "No messages to show."));
    }

    const earlier = y.button("Earlier", "history", async () => {
      const toolArgs = { chat_id: chat.chat_id, limit: PAGE };
      const oldest = messages.find((m) => m.date && !m.pending);
      if (oldest) toolArgs.before = justAfter(oldest.date);
      const result = await y.callTool(GET_CHAT, toolArgs);
      const older = (result.items || []).filter((m) => !ids.has(m.message_id)).reverse();
      for (const m of older) ids.add(m.message_id);
      const fromBottom = wall.scrollHeight - wall.scrollTop;
      messages = older.concat(messages);
      paint();
      wall.scrollTop = wall.scrollHeight - fromBottom;
      if (!result.next_cursor) {
        earlier.button.hidden = true;
        start.hidden = false;
      }
      y.announce(older.length ? "Showing " + y.plural(older.length, "earlier message") + "." : "No earlier messages.");
    });
    const start = h("span", { class: "faint small", hidden: true }, "Start of chat");
    if (ctx.atStart) {
      earlier.button.hidden = true;
      start.hidden = false;
    }

    const sub = group ? "Group" : chat.phone || "";
    const head = h("header", { class: "convo-head" },
      ctx.back ? h("button", { class: "btn icon-only back", type: "button", "aria-label": ctx.backLabel || "Back to chats", onclick: ctx.back }, y.icon("back")) : null,
      avatar(chat),
      h("div", { class: "grow head-text" },
        h("h2", { class: "clip", dir: "auto" }, chatName(chat)),
        h("span", { class: "faint small clip" }, [sub, ctx.subtitle].filter(Boolean).join(" · "))),
      y.can.callTools() && chat.chat_id ? h("span", { class: "head-actions" }, earlier.button, start) : null);

    if (ctx.incomplete) notes.append(note("Some unread messages haven't been saved on this Mac yet, so they aren't shown. Open the chat in WhatsApp to load them.", "warn"));
    for (const w of ctx.warnings || []) if (w && w.message) notes.append(note(y.sentence(w.message), "warn"));

    const reply = ctx.reply === false ? null : replyBox(chat, ctx, (text, o) => {
      messages.push({ is_from_me: true, kind: "text", text, date: new Date().toISOString(), status: o.short, statusTone: o.tone, pending: true, message_id: "sent-" + messages.length });
      paint();
      wall.scrollTop = wall.scrollHeight;
    });

    paint();
    const node = h("section", { class: "pane", "aria-label": chatName(chat) }, head, notes, wall, earlier.error, reply);
    // Start at the first unread message, or at the newest.
    const place = () => {
      const mark = wall.querySelector(".divider.unread");
      wall.scrollTop = mark ? Math.max(0, mark.offsetTop - wall.offsetTop - 8) : wall.scrollHeight;
    };
    placers.set(node, place);
    requestAnimationFrame(() => { if (wall.clientHeight) place(); });
    return node;
  }

  const placers = new WeakMap();

  function blockedFrom(data) {
    return { canSend: data.can_send === true, blocked: typeof data.send_blocked === "string" ? data.send_blocked : "" };
  }

  // ---- chat lists: unread and search_chats -----------------------------------

  function chatList(data, unreadMode) {
    let chats = Array.isArray(data.items) ? data.items.slice() : [];
    if (!chats.length) {
      if (unreadMode) y.state("empty", "No unread WhatsApp messages", "Every chat is read. " + READING);
      else y.state("empty", "No chats matched", "Try another name or phone number, or include archived chats.");
      return;
    }
    const send = blockedFrom(data);
    const aside = h("span", { class: "aside" });
    const list = h("ul", { class: "chat-list" });
    const empty = h("li", { class: "chat-empty faint small", hidden: true }, "No chats match.");
    const pane = h("div", { class: "pane-slot" });
    const split = h("div", { class: "split" });
    const opened = new Map();
    const rows = new Map();
    let current = null;
    let cursor = data.next_cursor;

    function count() {
      if (!unreadMode) {
        aside.textContent = y.plural(chats.length, "chat") + (cursor ? " · more available" : "");
        return;
      }
      const unread = chats.reduce((n, c) => n + (c.unread_count || 0), 0);
      const withUnread = chats.filter((c) => c.unread_count > 0).length;
      const marked = chats.filter((c) => !(c.unread_count > 0) && c.marked_unread).length;
      aside.textContent = [
        unread ? y.plural(unread, "unread message") + " in " + y.plural(withUnread, "chat") : "",
        marked ? marked + " marked unread" : "",
        cursor ? "more available" : "",
      ].filter(Boolean).join(" · ");
    }

    function row(chat) {
      const unread = chat.unread_count > 0;
      const button = h("button", { class: "chat-item" + (unread || chat.marked_unread ? " unread" : ""), type: "button", onclick: () => select(chat, true) },
        avatar(chat),
        h("span", { class: "mid" },
          h("span", { class: "line" },
            h("span", { class: "grow clip name", dir: "auto" }, chatName(chat)),
            h("span", { class: "num faint small" }, y.brief(chat.last_message_at))),
          h("span", { class: "line" },
            h("span", { class: "grow clip muted small", dir: "auto" }, preview(chat)),
            chat.archived ? h("span", { class: "tag" }, "Archived") : null,
            unread ? h("span", { class: "count", "aria-label": y.plural(chat.unread_count, "unread message") }, String(chat.unread_count))
              : chat.marked_unread ? h("span", { class: "dotmark", role: "img", "aria-label": "Marked as unread" }) : null)));
      rows.set(chat, button);
      return h("li", {}, button);
    }

    // In a narrow card the list and the chat take turns; a chat opens only when the owner picks one.
    // Opened chats stay in the pane, hidden when not chosen, and each keeps its place:
    // hiding a scrolled box forgets its position, so it's saved on the way out.
    const keyOf = (chat) => chat.chat_id || chatName(chat);
    const offsets = new WeakMap();
    function leave() {
      const node = current && opened.get(keyOf(current));
      const wall = node && node.querySelector(".wall");
      if (wall && wall.clientHeight) offsets.set(node, wall.scrollHeight - wall.scrollTop);
    }
    function reveal(node) {
      const wall = node.querySelector(".wall");
      if (!wall) return;
      if (offsets.has(node)) wall.scrollTop = wall.scrollHeight - offsets.get(node);
      else if (placers.has(node)) placers.get(node)();
    }

    function select(chat, picked) {
      leave();
      current = chat;
      for (const [c, button] of rows) {
        if (c === chat) button.setAttribute("aria-current", "true");
        else button.removeAttribute("aria-current");
      }
      if (picked) split.classList.add("reading");
      const key = keyOf(chat);
      if (!opened.has(key)) {
        opened.set(key, open(chat));
        pane.append(opened.get(key));
      }
      const node = opened.get(key);
      for (const child of pane.children) child.hidden = child !== node;
      reveal(node);
      if (picked && split.classList.contains("narrow")) {
        const wall = node.querySelector(".wall");
        if (wall) wall.focus();
      }
    }

    const back = () => {
      leave();
      split.classList.remove("reading");
      const button = current && rows.get(current);
      if (button) button.focus();
    };

    function open(chat) {
      const preloaded = Array.isArray(chat.messages) && chat.messages.length ? chat.messages
        : chat.latest_message ? [chat.latest_message] : null;
      const ctx = Object.assign({}, send, { back, warnings: data.warnings });
      if (preloaded) {
        return conversation(chat, preloaded, Object.assign(ctx, {
          unread: Array.isArray(chat.messages) && chat.messages.length ? chat.unread_count : 0,
          subtitle: !(chat.unread_count > 0) && chat.marked_unread ? "Marked as unread" : "",
          incomplete: chat.incomplete,
        }));
      }
      const wall = h("div", { class: "wall" });
      const slot = h("section", { class: "pane", "aria-label": chatName(chat) },
        h("header", { class: "convo-head" },
          h("button", { class: "btn icon-only back", type: "button", "aria-label": "Back to chats", onclick: back }, y.icon("back")),
          avatar(chat),
          h("div", { class: "grow head-text" }, h("h2", { class: "clip", dir: "auto" }, chatName(chat)),
            h("span", { class: "faint small" }, chat.kind === "group" ? "Group" : chat.phone || ""))),
        wall);
      if (!y.can.callTools() || !chat.chat_id) {
        wall.append(h("p", { class: "wall-empty" }, "Ask the assistant to open this chat."));
        return slot;
      }
      const load = () => {
        y.clear(wall);
        wall.append(h("p", { class: "wall-empty" }, "Loading messages…"));
        y.callTool(GET_CHAT, { chat_id: chat.chat_id, limit: PAGE }).then((result) => {
          const view = conversation(result.chat || chat, result.items, Object.assign(blockedFrom(result), {
            back, warnings: result.warnings, atStart: !result.next_cursor, empty: "This chat has no messages on this Mac.",
          }));
          view.hidden = slot.hidden;
          opened.set(keyOf(chat), view);
          if (slot.isConnected) slot.replaceWith(view);
        }, (err) => {
          y.clear(wall);
          wall.append(h("div", { class: "wall-empty" },
            h("p", { class: "danger" }, y.describe(err)),
            h("button", { class: "btn", type: "button", onclick: load }, "Try again")));
        });
      };
      load();
      return slot;
    }

    const filter = h("input", { type: "search", class: "filter-input", placeholder: "Filter chats", "aria-label": "Filter chats", autocomplete: "off", spellcheck: "false" });
    filter.addEventListener("input", () => {
      const q = oneLine(filter.value).toLocaleLowerCase();
      let shown = 0;
      for (const [chat, button] of rows) {
        const hit = !q || chatName(chat).toLocaleLowerCase().includes(q) || String(chat.phone || "").replace(/\s/g, "").includes(q.replace(/\s/g, ""));
        button.parentElement.hidden = !hit;
        if (hit) shown++;
      }
      empty.hidden = shown > 0;
    });

    const more = h("div", { class: "list-more" });
    function paintMore() {
      y.clear(more);
      if (!cursor) return;
      const tool = y.toolName();
      if (!tool || !y.can.callTools()) {
        more.append(h("p", { class: "faint small" }, "More chats are available. Ask the assistant for the next page."));
        return;
      }
      const b = y.button("Show more chats", null, async () => {
        const next = await y.callTool(tool, Object.assign({}, y.args, { cursor }));
        const added = Array.isArray(next.items) ? next.items : [];
        for (const chat of added) list.insertBefore(row(chat), empty);
        chats = chats.concat(added);
        cursor = next.next_cursor;
        count();
        paintMore();
        y.announce(y.plural(added.length, "more chat") + " shown.");
      });
      y.add(more, [b.button, b.error]);
    }

    y.add(list, [chats.map(row), empty]);
    y.add(split, [
      h("nav", { class: "chats", "aria-label": "Chats" }, h("label", { class: "filter" }, y.icon("search"), filter), list, more),
      pane,
    ]);
    count();
    paintMore();
    y.add(y.app, [
      h("header", { class: "bar" }, h("h1", {}, unreadMode ? "WhatsApp · Unread" : "WhatsApp · Chats"), aside),
      split,
      h("p", { class: "note" }, READING),
    ]);

    new ResizeObserver(() => split.classList.toggle("narrow", split.clientWidth < 520)).observe(split);
    const first = unreadMode ? chats.find((c) => Array.isArray(c.messages) && c.messages.length) || chats[0] : null;
    if (first) select(first, false);
    else pane.append(h("section", { class: "pane placeholder" }, h("p", { class: "wall-empty" }, y.icon("people"), h("span", {}, "Choose a chat to read it here."))));
  }

  // ---- one chat -------------------------------------------------------------

  function chatView(data) {
    const chat = data.chat || {};
    const items = Array.isArray(data.items) ? data.items : [];
    const unreadOnly = data.unread_only === true;
    const ctx = Object.assign(blockedFrom(data), {
      unread: unreadOnly ? chat.unread_count || items.length : 0,
      warnings: data.warnings,
      incomplete: data.incomplete,
      atStart: !data.next_cursor && !unreadOnly && !y.args.after,
      empty: unreadOnly ? "No unread messages in this chat." : "No messages in this range.",
    });
    if (unreadOnly && !items.length && data.latest_message) {
      ctx.subtitle = "No unread messages";
    }
    y.add(y.app, [
      h("div", { class: "convo solo" }, conversation(chat, items, ctx)),
      h("p", { class: "note" }, READING),
    ]);
  }

  // ---- search results -------------------------------------------------------

  function searchView(data) {
    let items = Array.isArray(data.items) ? data.items : [];
    const query = typeof y.args.query === "string" ? y.args.query : "";
    if (!items.length) {
      y.state("empty", "No messages matched", data.scan_limit_reached
        ? "Only the most recent messages were searched. Try a date range or a specific chat."
        : "Try other words, another chat, or a longer date range.");
      return;
    }
    const results = h("div", { class: "results-list" });
    const aside = h("span", { class: "aside" });
    const groups = new Map();
    let cursor = data.next_cursor;
    const top = h("div", {});

    function count() {
      aside.textContent = [y.plural(items.length, "message"), query ? "for “" + oneLine(query) + "”" : "", cursor ? "· more available" : ""].filter(Boolean).join(" ");
    }

    function place(list) {
      for (const m of list) {
        const id = m.chat_id || "";
        let g = groups.get(id);
        if (!g) {
          const chat = { chat_id: m.chat_id, name: m.chat_name, kind: isGroupID(m.chat_id) ? "group" : "direct" };
          const wall = h("div", { class: "wall short" });
          const open = y.can.callTools() && m.chat_id ? y.button("Open chat", null, async () => {
            const result = await y.callTool(GET_CHAT, { chat_id: m.chat_id, limit: PAGE });
            const view = conversation(result.chat || chat, result.items, Object.assign(blockedFrom(result), {
              back: () => { y.clear(y.app); y.app.append(top); },
              backLabel: "Back to results",
              warnings: result.warnings,
              atStart: !result.next_cursor,
            }));
            y.clear(y.app);
            y.add(y.app, [h("div", { class: "convo solo" }, view), h("p", { class: "note" }, READING)]);
            const back = y.app.querySelector(".back");
            if (back) back.focus();
          }) : null;
          const head = h("header", { class: "convo-head" }, avatar(chat),
            h("div", { class: "grow head-text" }, h("h2", { class: "clip", dir: "auto" }, chatName(chat)), h("span", { class: "faint small hits" })),
            open ? h("span", { class: "head-actions" }, open.button) : null);
          g = { chat, wall, head, list: [], node: h("section", { class: "convo" }, head, open ? open.error : null, wall) };
          groups.set(id, g);
          results.append(g.node);
        }
        g.list.push(m);
      }
      for (const g of groups.values()) {
        y.clear(g.wall);
        for (const m of g.list.slice().reverse()) {
          g.wall.append(bubble(m, { senders: g.chat.kind === "group", withDay: true, query }));
        }
        g.head.querySelector(".hits").textContent = y.plural(g.list.length, "match", "matches");
      }
    }

    const more = h("div", { class: "list-more" });
    function paintMore() {
      y.clear(more);
      if (!cursor) return;
      const tool = y.toolName();
      if (!tool || !y.can.callTools()) {
        more.append(h("p", { class: "faint small" }, "More messages match. Ask the assistant for the next page."));
        return;
      }
      const b = y.button("Show more", null, async () => {
        const next = await y.callTool(tool, Object.assign({}, y.args, { cursor }));
        const added = Array.isArray(next.items) ? next.items : [];
        items = items.concat(added);
        place(added);
        cursor = next.next_cursor;
        count();
        paintMore();
        y.announce(y.plural(added.length, "more message") + " shown.");
      });
      y.add(more, [b.button, b.error]);
    }

    place(items);
    count();
    paintMore();
    y.add(top, [
      h("header", { class: "bar" }, h("h1", {}, "WhatsApp · Search"), aside),
      data.scan_limit_reached ? note("Only the most recent " + (data.scanned || "") + " messages were searched. Narrow the search to a chat or dates to look further back.", "warn") : null,
      results,
      more,
      h("p", { class: "note" }, READING),
    ]);
    y.app.append(top);
  }

  // ---- send results ----------------------------------------------------------

  function recipientHead(r, subtitle) {
    const chat = { chat_id: r.chat_id, name: r.name || r.phone, phone: r.phone, kind: r.kind };
    return h("header", { class: "convo-head" }, avatar(chat),
      h("div", { class: "grow head-text" }, h("h2", { class: "clip", dir: "auto" }, chatName(chat)),
        h("span", { class: "faint small" }, subtitle || (r.kind === "group" ? "Group" : r.phone || ""))));
  }

  function sentView(data) {
    const r = data.recipient || {};
    const text = typeof y.args.text === "string" ? y.args.text : "";
    const o = outcome(data);
    y.add(y.app, [
      h("header", { class: "bar" }, h("h1", {}, "WhatsApp · Message")),
      h("div", { class: "convo" },
        recipientHead(r, data.known_recipient === false ? "No earlier chat on this Mac" : ""),
        text ? h("div", { class: "wall short" }, bubble({ is_from_me: true, kind: "text", text, date: new Date().toISOString(), status: o.short, statusTone: o.tone }, {})) : null),
      statusCard(data),
    ]);
  }

  // ---- errors a view can act on ---------------------------------------------

  function candidatesView(err, toolArgs) {
    const sending = typeof toolArgs.text === "string";
    const asked = toolArgs.group_name || toolArgs.contact || toolArgs.phone || "";
    const list = h("ul", { class: "pick" });
    const outcomeSlot = h("div", {});
    // One choice at a time. Once a send may have run, the choices go away for good,
    // so the same text can't be sent twice or to a second chat.
    const settle = (node) => {
      for (const action of list.querySelectorAll(".pick-action")) action.remove();
      y.clear(outcomeSlot);
      outcomeSlot.append(node);
    };
    for (const c of err.details.candidates.slice(0, 10)) {
      if (!c || typeof c !== "object") continue;
      const action = y.can.callTools() && c.chat_id
        ? y.button(sending ? "Send here" : "Open", sending ? "send" : "open", async () => {
          if (list.inert) return;
          list.inert = true;
          try {
            if (sending) {
              let result;
              try {
                result = await y.callTool(SEND, { chat_id: c.chat_id, text: toolArgs.text });
              } catch (failure) {
                if (NOT_SENT.has(failure.code)) throw failure;
                settle(statusCard({ status: "unknown" }, h("span", {}, y.describe(failure))));
                y.tellModel("Chose " + chatName(c) + " for the WhatsApp message; the send was not confirmed.");
                return;
              }
              settle(statusCard(result));
              y.tellModel("Chose " + chatName(c) + " and sent the WhatsApp message from the view: " + outcome(result).title.toLowerCase() + ".");
              return;
            }
            const result = await y.callTool(GET_CHAT, { chat_id: c.chat_id, limit: PAGE });
            y.clear(y.app);
            chatView(result);
            y.tellModel("Chose the WhatsApp chat " + chatName(c) + ".");
          } finally {
            list.inert = false;
          }
        })
        : null;
      list.append(h("li", {}, avatar(c),
        h("div", { class: "grow head-text" }, h("span", { class: "clip name", dir: "auto" }, chatName(c)),
          h("span", { class: "faint small" }, [
            c.kind === "group" ? (c.is_member === false ? "Group you left" : "Group") : c.phone,
            c.last_message_at ? "last message " + y.brief(c.last_message_at) : "",
          ].filter(Boolean).join(" · "))),
        action ? h("span", { class: "pick-action" }, action.button, action.error) : null));
    }
    y.add(y.app, [
      h("header", { class: "bar" }, h("h1", {}, "WhatsApp · Choose a chat")),
      h("p", { class: "lead" }, "More than one chat matches" + (asked ? " “" + asked + "”" : "") + ". " +
        (sending ? "Choose where to send this message." : "Choose the one to open.")),
      sending && toolArgs.text ? h("div", { class: "wall short" }, bubble({ is_from_me: true, kind: "text", text: toolArgs.text }, {})) : null,
      list,
      outcomeSlot,
    ]);
  }

  function fail(err, toolArgs) {
    const a = toolArgs || {};
    if (err.code === "ambiguous_identifier" && err.details && Array.isArray(err.details.candidates) && err.details.candidates.length) {
      candidatesView(err, a);
      return true;
    }
    const sending = y.toolName() === SEND || typeof a.text === "string";
    if (!sending) return false;
    if (err.code === "outcome_unknown") {
      y.add(y.app, [h("header", { class: "bar" }, h("h1", {}, "WhatsApp · Message")), statusCard({ status: "unknown" })]);
      return true;
    }
    if (err.code === "rate_limited") {
      y.add(y.app, [h("header", { class: "bar" }, h("h1", {}, "WhatsApp · Message")),
        h("div", { class: "result r-unknown", role: "status" }, y.icon("alert"),
          h("div", {}, h("strong", {}, "Wait before sending again"), h("span", {}, y.sentence(err.message) + " The message wasn't sent.")))]);
      return true;
    }
    return false;
  }

  function render(data) {
    if (typeof data.status === "string" && data.recipient) return sentView(data);
    if (data.chat && Array.isArray(data.items)) return chatView(data);
    const items = Array.isArray(data.items) ? data.items : [];
    if ("unread_chats" in data || items.some((c) => Array.isArray(c.messages))) return chatList(data, true);
    if (items.some((m) => "message_id" in m) || "scanned" in data || y.toolName() === "whatsapp_search_messages") return searchView(data);
    return chatList(data, y.toolName() === "whatsapp_get_unread");
  }

  y.start({
    name: "WhatsApp",
    waiting: () => "Reading WhatsApp",
    failed: "WhatsApp couldn't complete this request",
    render,
    fail,
  });
})();
