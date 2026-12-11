"use strict";
(() => {
  const y = footbridge;
  const { h } = y;

  const fact = (label, value) => (value ? [h("dt", {}, label), h("dd", {}, value)] : null);
  const HEADINGS = {
    calendar_create_event: "Event created",
    calendar_update_event: "Event updated",
    calendar_reschedule_event: "Event rescheduled",
  };

  // All-day events are keyed by their calendar date, not an instant, so they
  // never drift into a neighbouring day in another time zone.
  function startOf(e) {
    if (e.all_day && typeof e.start === "string") return y.parseWhen(e.start.slice(0, 10));
    return y.parseWhen(e.occurrence_start || e.start);
  }

  function endOf(e) {
    if (e.all_day && typeof e.end === "string") {
      const day = y.parseWhen(e.end.slice(0, 10));
      // An exclusive midnight end belongs to the previous day.
      if (day && e.end.slice(10, 19) === "T00:00:00") day.date.setDate(day.date.getDate() - 1);
      return day;
    }
    return y.parseWhen(e.end);
  }

  function range(e) {
    const start = startOf(e), end = endOf(e);
    if (!start) return "";
    if (e.all_day) {
      const first = y.format(start, { weekday: "short", month: "short", day: "numeric" });
      if (!end || y.dayKey(end) <= y.dayKey(start)) return first + " · All day";
      return first + " – " + y.format(end, { weekday: "short", month: "short", day: "numeric" }) + " · All day";
    }
    if (!end) return y.full(e.start);
    if (y.dayKey(start) === y.dayKey(end)) {
      return y.format(start, { weekday: "short", month: "short", day: "numeric" }) + " · " + y.time(start) + " – " + y.time(end);
    }
    return y.full(e.start) + " – " + y.full(e.end);
  }

  const attendee = (a) => {
    const name = a.name || a.email || "Guest";
    const status = a.status && a.status !== "unknown" ? " (" + a.status.replace(/_/g, " ") + ")" : "";
    return name + (a.is_current_user ? " — you" : "") + status;
  };

  function render(data, args) {
    if (data.event) {
      const heading = HEADINGS[y.toolName()] || "Event";
      y.add(y.app, [
        h("header", { class: "bar" }, h("h1", {}, heading), h("span", { class: "aside" }, data.event.calendar_title || "")),
        h("ul", { class: "list" }, h("li", {}, event(data.event, true))),
      ]);
      return;
    }
    const items = Array.isArray(data.items) ? data.items : [];
    if (!items.length) {
      y.state("empty", "No events in this range", "Try a longer date range or include more calendars.");
      return;
    }
    const total = typeof data.total === "number" ? data.total : items.length;
    const aside = [items.length < total ? "showing " + items.length : "", data.next_cursor ? "more available" : ""].filter(Boolean).join(" · ");
    const groups = new Map();
    for (const e of items) {
      const when = startOf(e);
      const key = when ? y.dayKey(when) : "";
      if (!groups.has(key)) groups.set(key, { when, events: [] });
      groups.get(key).events.push(e);
    }
    const out = [h("header", { class: "bar" }, h("h1", {}, y.plural(total, "event")), h("span", { class: "aside" }, aside))];
    for (const { when, events } of groups.values()) {
      out.push(h("h2", { class: "group-title" }, when ? y.dayLabel(when) : "Undated", h("span", { class: "aside" }, y.plural(events.length, "event"))));
      out.push(h("ul", { class: "list" }, events.map((e) => h("li", {}, event(e, false)))));
    }
    y.add(y.app, out);
  }

  function event(e, startOpen) {
    const start = startOf(e), end = endOf(e);
    const canceled = e.status === "canceled" || e.status === "cancelled";
    const timeCell = e.all_day
      ? h("div", { class: "when small muted" }, "All day")
      : h("div", { class: "when small num" }, start ? y.time(start) : "", end ? h("div", { class: "faint" }, y.time(end)) : null);
    const summary = h("summary", { class: "row event-row" },
      timeCell,
      h("div", { class: "grow" },
        h("div", { class: "line" },
          h("span", { class: "clip strong" + (canceled ? " done" : "") }, e.title || "(Untitled event)"),
          e.is_recurring ? h("span", { class: "faint" }, y.icon("repeat", "Repeats")) : null,
          canceled ? h("span", { class: "tag alert" }, "Canceled") : null),
        h("div", { class: "line small muted" },
          h("span", { class: "clip" }, [e.calendar_title, e.location].filter(Boolean).join(" · ")),
          Array.isArray(e.attendees) && e.attendees.length ? h("span", { class: "faint line" }, y.icon("people"), String(e.attendees.length)) : null)));
    const details = h("details", { open: startOpen }, summary, panel(e));
    return details;
  }

  function panel(e) {
    const attendees = Array.isArray(e.attendees) ? e.attendees : [];
    const body = [
      h("dl", { class: "facts" },
        fact("When", range(e)),
        fact("Calendar", e.calendar_title),
        fact("Location", e.location),
        fact("Repeats", e.is_recurring ? (e.is_detached ? "Yes — this occurrence was changed" : "Yes") : ""),
        fact("Status", e.status && e.status !== "none" ? e.status : ""),
        fact("Show as", e.availability && e.availability !== "not_supported" ? e.availability : ""),
        fact("Guests", attendees.map(attendee).join(", "))),
    ];
    if (e.notes) {
      body.push(h("pre", { class: "body" }, e.notes));
      if (e.notes_truncated) body.push(h("p", { class: "note" }, "The notes are longer than shown here."));
    }
    const actions = [];
    if (y.can.callTools() && e.event_id) {
      const open = y.button("Open in Calendar", "open", async () => {
        const params = { event_id: e.event_id };
        if (e.is_recurring && e.occurrence_start) params.occurrence_start = e.occurrence_start;
        await y.callTool("calendar_open_event", params);
        y.announce("Opened in Calendar");
      });
      actions.push(open.button, open.error);
    }
    if (y.can.openLinks() && typeof e.url === "string" && /^https?:\/\//i.test(e.url)) {
      const link = y.button("Open link", "link", async () => y.openLink(e.url));
      actions.push(link.button);
    }
    if (actions.length) body.push(h("div", { class: "actions" }, actions));
    return h("div", { class: "panel" }, body);
  }

  y.start({
    name: "Calendar",
    waiting: () => "Fetching events",
    failed: "Calendar couldn't complete this request",
    render,
  });
})();
