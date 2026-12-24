"use strict";
// Footbridge MCP Apps view runtime: JSON-RPC over postMessage with the host
// (protocol 2026-01-26), safe DOM construction, and shared formatting.
const footbridge = (() => {
  const PROTOCOL = "2026-01-26";
  const NS = "http://www.w3.org/2000/svg";
  const root = document.documentElement;
  const app = document.getElementById("app");
  const pending = new Map();
  let nextID = 1;
  let context = {};
  let host = {};
  let view = null;
  let args = {};
  let modelNotes = [];

  const post = (message) => window.parent.postMessage(message, "*");

  function request(method, params) {
    const id = nextID++;
    return new Promise((resolve, reject) => {
      pending.set(id, { resolve, reject });
      post({ jsonrpc: "2.0", id, method, params: params || {} });
    });
  }
  const notify = (method, params) => post({ jsonrpc: "2.0", method, params: params || {} });
  const reply = (id, result) => post({ jsonrpc: "2.0", id, result });

  function applyContext(next) {
    if (!next || typeof next !== "object") return;
    context = Object.assign({}, context, next);
    if (next.theme === "light" || next.theme === "dark") root.style.colorScheme = next.theme;
    const vars = next.styles && next.styles.variables;
    if (vars && typeof vars === "object") {
      for (const [name, value] of Object.entries(vars)) {
        if (/^--[a-z0-9-]+$/.test(name) && typeof value === "string" && value.length < 400) {
          root.style.setProperty(name, value);
        }
      }
    }
  }

  window.addEventListener("message", (event) => {
    if (event.source !== window.parent) return;
    const msg = event.data;
    if (!msg || typeof msg !== "object" || msg.jsonrpc !== "2.0") return;
    if (msg.method === undefined) {
      const waiter = pending.get(msg.id);
      if (!waiter) return;
      pending.delete(msg.id);
      if (msg.error) waiter.reject(new Error(msg.error.message || "The host rejected the request."));
      else waiter.resolve(msg.result);
      return;
    }
    const params = msg.params || {};
    switch (msg.method) {
      case "ui/resource-teardown":
      case "ping":
        if (msg.id !== undefined) reply(msg.id, {});
        return;
      case "ui/notifications/host-context-changed":
        applyContext(params);
        return;
      case "ui/notifications/tool-input":
        args = params.arguments || {};
        if (!view.rendered) state("loading", view.waiting(args));
        return;
      case "ui/notifications/tool-result":
        show(params);
        return;
      case "ui/notifications/tool-cancelled":
        if (!view.rendered) state("empty", "Request cancelled", sentence(params.reason) || "The tool call did not finish.");
        return;
      default:
        if (msg.id !== undefined) post({ jsonrpc: "2.0", id: msg.id, error: { code: -32601, message: "Method not found" } });
    }
  });

  // An image a tool returns arrives as image content beside the JSON. Views get it as a data: URI,
  // which the Content Security Policy allows, and only for the image types tools return.
  function imageOf(content) {
    if (!Array.isArray(content)) return null;
    const block = content.find((c) => c && c.type === "image" && typeof c.data === "string");
    if (!block || !/^image\/(png|jpeg|gif|webp)$/.test(block.mimeType) || !/^[A-Za-z0-9+/]+={0,2}$/.test(block.data)) return null;
    return "data:" + block.mimeType + ";base64," + block.data;
  }

  function payload(result) {
    if (!result || typeof result !== "object") return { error: "The tool returned no result." };
    let data = result.structuredContent;
    let text = "";
    if (Array.isArray(result.content)) {
      const block = result.content.find((c) => c && c.type === "text" && typeof c.text === "string");
      if (block) text = block.text;
    }
    if (data === undefined && text) {
      try { data = JSON.parse(text); } catch (_) { data = undefined; }
    }
    if (result.isError || (data && data.error)) {
      const e = (data && data.error) || {};
      const details = e.details && typeof e.details === "object" ? e.details : undefined;
      return { error: e.message || text || "The tool failed.", code: e.code, details };
    }
    if (!data || typeof data !== "object") return { error: "The tool returned a result this view cannot display." };
    return { data, image: imageOf(result.content) };
  }

  function show(result) {
    const out = payload(result);
    if (out.error) {
      if (view.fail) {
        clear(app);
        try {
          if (view.fail({ message: out.error, code: out.code, details: out.details }, args)) {
            view.rendered = true;
            return;
          }
        } catch (_) { /* fall back to the shared error state */ }
      }
      state("error", view.failed, describe({ message: out.error, code: out.code }));
      return;
    }
    try {
      view.rendered = true;
      clear(app);
      view.render(out.data, args);
    } catch (err) {
      state("error", "This result could not be displayed", String(err && err.message || err));
    }
  }

  // ---- host capabilities -------------------------------------------------

  const can = {
    callTools: () => !!host.serverTools,
    openLinks: () => !!host.openLinks,
    updateContext: () => !!host.updateModelContext,
  };

  async function call(name, toolArgs) {
    if (!can.callTools()) throw new Error("This host does not allow views to run tools.");
    const out = payload(await request("tools/call", { name, arguments: toolArgs }));
    if (out.error) {
      const err = new Error(out.error);
      err.code = out.code;
      err.details = out.details;
      throw err;
    }
    return out;
  }

  async function callTool(name, toolArgs) { return (await call(name, toolArgs)).data; }

  // callToolImage returns a tool's image as a data: URI, or null when it returned none.
  async function callToolImage(name, toolArgs) { return (await call(name, toolArgs)).image; }

  function openLink(url) {
    if (!can.openLinks() || typeof url !== "string" || !/^https?:\/\//i.test(url)) return;
    request("ui/open-link", { url }).catch(() => {});
  }

  // Each update replaces the previous one, so keep a short running log.
  function tellModel(line) {
    if (!can.updateContext()) return;
    modelNotes = modelNotes.concat(line).slice(-12);
    request("ui/update-model-context", {
      content: [{ type: "text", text: "Actions the user took in the " + view.name + " view:\n- " + modelNotes.join("\n- ") }],
    }).catch(() => {});
  }

  function toolName() {
    const info = context.toolInfo;
    return info && info.tool && typeof info.tool.name === "string" ? info.tool.name : "";
  }

  // ---- DOM ---------------------------------------------------------------

  function clear(node) { while (node.firstChild) node.removeChild(node.firstChild); }

  function add(node, children) {
    for (const child of [children].flat(Infinity)) {
      if (child === null || child === undefined || child === false || child === "") continue;
      node.append(child instanceof Node ? child : String(child));
    }
    return node;
  }

  // h builds elements without parsing markup; strings always become text.
  function h(tag, props, ...children) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props || {})) {
      if (value === undefined || value === null || value === false) continue;
      if (key === "class") node.className = value;
      else if (key.startsWith("on")) node.addEventListener(key.slice(2), value);
      else node.setAttribute(key, value === true ? "" : String(value));
    }
    return add(node, children);
  }

  const ICONS = {
    open: ["M14 4h6v6", "M20 4l-8.5 8.5", "M18 13.5V19a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5.5"],
    check: ["M5.5 12.5l4 4 9-9"],
    clip: ["M19.5 11.5l-7.8 7.8a4.8 4.8 0 0 1-6.8-6.8l8.1-8.1a3.2 3.2 0 0 1 4.5 4.5l-8.1 8.1a1.6 1.6 0 0 1-2.3-2.3l7.4-7.4"],
    lock: ["M8 11V8a4 4 0 0 1 8 0v3", "M6.5 11h11a1 1 0 0 1 1 1v7a1 1 0 0 1-1 1h-11a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1z"],
    flag: ["M6 21V4", "M6 4.5h10.5l-2 4 2 4H6"],
    repeat: ["M16.5 3l3 3-3 3", "M4.5 11V9.5a3.5 3.5 0 0 1 3.5-3.5h11.5", "M7.5 21l-3-3 3-3", "M19.5 13v1.5a3.5 3.5 0 0 1-3.5 3.5H4.5"],
    place: ["M12 21s-6.5-5.6-6.5-11.2a6.5 6.5 0 0 1 13 0C18.5 15.4 12 21 12 21z", "M12 12.3a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5z"],
    people: ["M9 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7z", "M3 20c.6-3.4 3-5.5 6-5.5s5.4 2.1 6 5.5", "M16 4.3a3.5 3.5 0 0 1 0 6.4", "M18 14.8c1.6.8 2.7 2.6 3 5.2"],
    link: ["M10 14a4 4 0 0 0 5.7 0l3.1-3.1a4 4 0 0 0-5.7-5.7l-1.2 1.2", "M14 10a4 4 0 0 0-5.7 0l-3.1 3.1a4 4 0 0 0 5.7 5.7l1.2-1.2"],
    envelope: ["M4 6.5h16v11H4z", "M4.5 7l7.5 6 7.5-6"],
    alert: ["M12 9v4", "M12 16.5v.01", "M10.4 4.2L3 17.5a1.8 1.8 0 0 0 1.6 2.7h14.8a1.8 1.8 0 0 0 1.6-2.7L13.6 4.2a1.8 1.8 0 0 0-3.2 0z"],
    trash: ["M4.5 7h15", "M9.5 7V4.5h5V7", "M6.5 7l1 13h9l1-13"],
    search: ["M10.5 17a6.5 6.5 0 1 0 0-13 6.5 6.5 0 0 0 0 13z", "M15.5 15.5L20 20"],
    send: ["M4.5 12L20 4.5 15.5 20l-3-6.5z", "M12.5 13.5L20 4.5"],
    history: ["M4.5 12a7.5 7.5 0 1 0 2.2-5.3", "M4.5 4.5v3.2h3.2", "M12 8v4.3l3 1.8"],
    back: ["M14.5 5.5L8 12l6.5 6.5"],
    mic: ["M12 3.5a2.5 2.5 0 0 1 2.5 2.5v5.5a2.5 2.5 0 0 1-5 0V6A2.5 2.5 0 0 1 12 3.5z", "M6.5 11a5.5 5.5 0 0 0 11 0", "M12 16.5V20"],
    photo: ["M4.5 5.5h15v13h-15z", "M4.5 15.5l4.5-4.5 4 4 2.5-2.5 4 4", "M15.5 9.5h.01"],
    play: ["M9 7.5v9l7.5-4.5z"],
    doc: ["M7 3.5h7l4 4v13H7z", "M14 3.5v4h4", "M9.5 12.5h6", "M9.5 16h6"],
    person: ["M12 11.5a3.75 3.75 0 1 0 0-7.5 3.75 3.75 0 0 0 0 7.5z", "M5 20c.8-3.6 3.6-5.8 7-5.8s6.2 2.2 7 5.8"],
  };

  function icon(name, label) {
    const svg = document.createElementNS(NS, "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("class", "icon");
    if (label) {
      svg.setAttribute("role", "img");
      svg.setAttribute("aria-label", label);
    } else {
      svg.setAttribute("aria-hidden", "true");
    }
    for (const d of ICONS[name] || []) {
      const path = document.createElementNS(NS, "path");
      path.setAttribute("d", d);
      svg.append(path);
    }
    return svg;
  }

  function announce(text) {
    const live = document.getElementById("announce");
    live.textContent = "";
    setTimeout(() => { live.textContent = text; }, 30);
  }

  // button runs an async action once at a time and reports failures beside it.
  function button(label, iconName, run) {
    const error = h("span", { class: "inline-error", role: "alert" });
    const btn = h("button", { class: "btn", type: "button" }, iconName ? icon(iconName) : null, h("span", {}, label));
    btn.addEventListener("click", async (event) => {
      event.stopPropagation();
      if (btn.getAttribute("aria-busy") === "true") return;
      error.textContent = "";
      btn.setAttribute("aria-busy", "true");
      btn.disabled = true;
      try {
        await run(btn);
      } catch (err) {
        error.textContent = describe(err);
      } finally {
        btn.removeAttribute("aria-busy");
        btn.disabled = false;
      }
    });
    return { button: btn, error };
  }

  function sentence(text) {
    if (typeof text !== "string" || !text.trim()) return "";
    const t = text.trim();
    return t.charAt(0).toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? "" : ".");
  }

  function describe(err) {
    const message = sentence(err && err.message) || "Something went wrong.";
    if (err && err.code === "app_disabled") return "This client no longer has access to this app.";
    return message;
  }

  function state(kind, title, detail) {
    clear(app);
    add(app, [h("div", { class: "state " + kind },
      h("div", { class: "title" }, kind === "error" ? icon("alert") : null, title),
      detail ? h("div", { class: "detail" }, detail) : null)]);
  }

  // ---- formatting --------------------------------------------------------

  function parseWhen(value) {
    if (typeof value !== "string" || !value) return null;
    const day = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
    if (day) return { date: new Date(+day[1], +day[2] - 1, +day[3]), dateOnly: true };
    const date = new Date(value);
    return isNaN(date.getTime()) ? null : { date, dateOnly: false };
  }

  function format(when, options) {
    const opts = Object.assign({}, options);
    if (!when.dateOnly && context.timeZone) opts.timeZone = context.timeZone;
    try {
      return new Intl.DateTimeFormat(context.locale || undefined, opts).format(when.date);
    } catch (_) {
      delete opts.timeZone;
      return new Intl.DateTimeFormat(undefined, opts).format(when.date);
    }
  }

  // dayKey is a locale-independent YYYY-MM-DD in the display time zone.
  function dayKey(when) {
    const opts = { year: "numeric", month: "2-digit", day: "2-digit" };
    if (!when.dateOnly && context.timeZone) opts.timeZone = context.timeZone;
    let formatter;
    try { formatter = new Intl.DateTimeFormat("en-US", opts); } catch (_) {
      delete opts.timeZone;
      formatter = new Intl.DateTimeFormat("en-US", opts);
    }
    const parts = {};
    for (const part of formatter.formatToParts(when.date)) parts[part.type] = part.value;
    return parts.year + "-" + parts.month + "-" + parts.day;
  }

  const now = (shiftDays) => ({ date: new Date(Date.now() + (shiftDays || 0) * 86400000), dateOnly: false });

  function dayOffset(when) {
    const key = dayKey(when);
    for (const offset of [0, 1, -1]) if (key === dayKey(now(offset))) return offset;
    return null;
  }

  const thisYear = (when) => dayKey(when).slice(0, 4) === dayKey(now()).slice(0, 4);

  function dayLabel(when) {
    const offset = dayOffset(when);
    const date = format(when, { weekday: "short", month: "short", day: "numeric" });
    if (offset === 0) return "Today · " + date;
    if (offset === 1) return "Tomorrow · " + date;
    if (offset === -1) return "Yesterday · " + date;
    return thisYear(when) ? format(when, { weekday: "long", month: "long", day: "numeric" }) : format(when, { weekday: "short", month: "short", day: "numeric", year: "numeric" });
  }

  function time(when) { return format(when, { hour: "numeric", minute: "2-digit" }); }

  // brief gives list timestamps: a time today, otherwise a date.
  function brief(value) {
    const when = parseWhen(value);
    if (!when) return "";
    const offset = dayOffset(when);
    if (offset === 0) return when.dateOnly ? "Today" : time(when);
    if (offset === -1) return "Yesterday";
    if (offset === 1) return "Tomorrow";
    return format(when, thisYear(when) ? { month: "short", day: "numeric" } : { month: "short", day: "numeric", year: "numeric" });
  }

  function isPast(value) {
    const when = parseWhen(value);
    if (!when) return false;
    return when.dateOnly ? dayKey(when) < dayKey(now()) : when.date.getTime() < Date.now();
  }

  function full(value) {
    const when = parseWhen(value);
    if (!when) return "";
    if (when.dateOnly) return format(when, { weekday: "short", month: "short", day: "numeric", year: "numeric" });
    return format(when, { weekday: "short", month: "short", day: "numeric", year: "numeric", hour: "numeric", minute: "2-digit" });
  }

  function bytes(n) {
    if (typeof n !== "number" || n < 0) return "";
    if (n < 1024) return n + " B";
    const units = ["KB", "MB", "GB"];
    let v = n / 1024, i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return (v >= 10 ? Math.round(v) : v.toFixed(1)) + " " + units[i];
  }

  function plural(n, one, many) { return n + " " + (n === 1 ? one : (many || one + "s")); }

  // htmlText renders sanitized HTML as plain text. DOMParser documents have
  // no browsing context, so nothing in them loads or runs.
  function htmlText(markup) {
    const doc = new DOMParser().parseFromString(String(markup), "text/html");
    for (const el of doc.body.querySelectorAll("script,style,template,noscript")) el.remove();
    for (const el of doc.body.querySelectorAll("br")) el.replaceWith("\n");
    for (const el of doc.body.querySelectorAll("div,li,tr")) el.append("\n");
    for (const el of doc.body.querySelectorAll("p,h1,h2,h3,h4,h5,h6,ul,ol,blockquote,pre,table")) { el.prepend("\n"); el.append("\n"); }
    for (const el of doc.body.querySelectorAll("li")) el.prepend("• ");
    return (doc.body.textContent || "").replace(/\n{3,}/g, "\n\n").trim();
  }

  // ---- lifecycle ---------------------------------------------------------

  let lastHeight = 0;
  function reportSize() {
    const height = Math.ceil(root.getBoundingClientRect().height);
    if (height !== lastHeight) {
      lastHeight = height;
      notify("ui/notifications/size-changed", { height });
    }
  }

  function start(definition) {
    view = Object.assign({ rendered: false, waiting: () => "Loading", failed: "The request failed" }, definition);
    state("loading", view.waiting({}));
    new ResizeObserver(reportSize).observe(root);
    request("ui/initialize", {
      protocolVersion: PROTOCOL,
      appInfo: { name: "footbridge-" + view.name.toLowerCase(), version: "1" },
      appCapabilities: { availableDisplayModes: ["inline"] },
    }).then((result) => {
      host = (result && result.hostCapabilities) || {};
      applyContext((result && result.hostContext) || {});
      notify("ui/notifications/initialized");
    }).catch(() => {
      notify("ui/notifications/initialized");
    });
  }

  return {
    start, h, add, clear, icon, button, state, announce, describe, sentence,
    callTool, callToolImage, openLink, tellModel, toolName, can,
    parseWhen, format, dayKey, dayOffset, dayLabel, time, brief, full, isPast, bytes, plural, htmlText,
    get args() { return args; },
    app,
  };
})();
