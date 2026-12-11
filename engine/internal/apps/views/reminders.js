"use strict";
(() => {
  const y = footbridge;
  const { h } = y;

  const HEADINGS = {
    reminders_create_reminder: "Reminder created",
    reminders_update_reminder: "Reminder updated",
    reminders_complete_reminder: "Reminder updated",
  };
  const PRIORITY = { high: "High priority", medium: "Medium priority", low: "Low priority" };

  function placeOf(r) {
    const alarm = (Array.isArray(r.alarms) ? r.alarms : []).find((a) => a && a.location && a.location.title);
    if (!alarm) return "";
    const when = alarm.proximity === "leaving" ? "When leaving " : alarm.proximity === "arriving" ? "When arriving at " : "";
    return when + alarm.location.title;
  }

  function dueLabel(value) {
    const when = y.parseWhen(value);
    if (!when) return "";
    const day = y.brief(value);
    if (when.dateOnly) return day;
    const offset = y.dayOffset(when);
    return offset === 0 ? "Today " + day : day + ", " + y.time(when);
  }

  function render(data, args) {
    if (data.reminder) {
      y.add(y.app, [
        h("header", { class: "bar" }, h("h1", {}, HEADINGS[y.toolName()] || "Reminder"), h("span", { class: "aside" }, data.reminder.list_title || "")),
        h("ul", { class: "list" }, h("li", {}, reminder(data.reminder))),
      ]);
      return;
    }
    const items = Array.isArray(data.items) ? data.items : [];
    if (!items.length) {
      const which = args && args.status === "completed" ? "No completed reminders matched" : "No reminders matched";
      y.state("empty", which, "Try another list, a different search, or include completed reminders.");
      return;
    }
    const total = typeof data.total === "number" ? data.total : items.length;
    const aside = h("span", { class: "aside" });
    const updateCount = () => {
      const open = items.filter((r) => !r.completed).length;
      aside.textContent = [
        open !== items.length ? open + " open" : "",
        items.length < total ? "showing " + items.length : "",
        data.next_cursor ? "more available" : "",
      ].filter(Boolean).join(" · ");
    };
    updateCount();
    const groups = new Map();
    for (const r of items) {
      const key = r.list_id || r.list_title || "";
      if (!groups.has(key)) groups.set(key, { title: r.list_title || "Reminders", items: [] });
      groups.get(key).items.push(r);
    }
    const out = [h("header", { class: "bar" }, h("h1", {}, y.plural(total, "reminder")), aside)];
    const grouped = groups.size > 1;
    for (const group of groups.values()) {
      if (grouped) out.push(h("h2", { class: "group-title" }, group.title, h("span", { class: "aside" }, String(group.items.length))));
      out.push(h("ul", { class: "list" }, group.items.map((r) => h("li", {}, reminder(r, updateCount)))));
    }
    y.add(y.app, out);
  }

  function reminder(r, updateCount) {
    const title = h("span", { class: "grow clip" }, r.title || "(Untitled reminder)");
    const meta = h("div", { class: "line small" });
    const error = h("div", { class: "inline-error", role: "alert" });
    const check = h("button", {
      class: "check", type: "button", role: "checkbox",
      "aria-label": r.title ? "Completed: " + r.title : "Completed",
      disabled: !y.can.callTools() || !r.reminder_id,
    }, y.icon("check"));

    const paint = () => {
      check.setAttribute("aria-checked", String(!!r.completed));
      title.className = "grow clip" + (r.completed ? " done" : "");
      y.clear(meta);
      const overdue = !r.completed && r.due && y.isPast(r.due);
      y.add(meta, [
        r.due ? h("span", { class: "num " + (overdue ? "danger" : "muted") }, (overdue ? "Overdue · " : "") + dueLabel(r.due)) : null,
        r.completed && r.completion_date ? h("span", { class: "faint" }, "Done " + y.brief(r.completion_date)) : null,
        PRIORITY[r.priority] ? h("span", { class: "tag" + (r.priority === "high" ? " alert" : "") }, PRIORITY[r.priority]) : null,
        Array.isArray(r.recurrence) && r.recurrence.length ? h("span", { class: "faint" }, y.icon("repeat", "Repeats")) : null,
        placeOf(r) ? h("span", { class: "faint" }, y.icon("place", "Location reminder")) : null,
      ]);
    };

    check.addEventListener("click", async () => {
      if (check.getAttribute("aria-busy") === "true") return;
      const next = !r.completed;
      error.textContent = "";
      check.setAttribute("aria-busy", "true");
      check.disabled = true;
      r.completed = next;
      paint();
      updateCount?.();
      try {
        const res = await y.callTool("reminders_complete_reminder", { reminder_id: r.reminder_id, completed: next });
        if (res && res.reminder) Object.assign(r, res.reminder);
        paint();
        y.announce(next ? "Marked complete" : "Marked not complete");
        y.tellModel((next ? "Completed" : "Marked not complete") + " reminder " + r.reminder_id + ".");
      } catch (err) {
        r.completed = !next;
        paint();
        error.textContent = y.describe(err);
      } finally {
        updateCount?.();
        check.removeAttribute("aria-busy");
        check.disabled = false;
      }
    });

    const details = h("details", { class: "grow" },
      h("summary", { class: "row" }, h("div", { class: "line" }, title), meta,
        r.notes ? h("div", { class: "clamp muted small preview" }, r.notes) : null),
      panel(r));
    paint();
    return h("div", { class: "reminder" }, check, h("div", { class: "grow" }, details, error));
  }

  function panel(r) {
    const body = [];
    const facts = [
      ["Due", r.due ? y.full(r.due) : ""],
      ["Starts", r.start ? y.full(r.start) : ""],
      ["List", r.list_title],
      ["Location", placeOf(r)],
      ["Link", typeof r.url === "string" ? r.url : ""],
    ].filter(([, v]) => v);
    if (facts.length) body.push(h("dl", { class: "facts" }, facts.map(([k, v]) => [h("dt", {}, k), h("dd", {}, v)])));
    if (r.notes) {
      body.push(h("pre", { class: "body" }, r.notes));
      if (r.notes_truncated) body.push(h("p", { class: "note" }, "The notes are longer than shown here."));
    }
    const actions = [];
    if (y.can.callTools() && r.reminder_id) {
      const open = y.button("Open in Reminders", "open", async () => {
        await y.callTool("reminders_open_reminder", { reminder_id: r.reminder_id });
        y.announce("Opened in Reminders");
      });
      actions.push(open.button, open.error);
    }
    if (y.can.openLinks() && typeof r.url === "string" && /^https?:\/\//i.test(r.url)) {
      actions.push(y.button("Open link", "link", async () => y.openLink(r.url)).button);
    }
    if (actions.length) body.push(h("div", { class: "actions" }, actions));
    return body.length ? h("div", { class: "panel" }, body) : null;
  }

  y.start({
    name: "Reminders",
    waiting: () => "Fetching reminders",
    failed: "Reminders couldn't complete this request",
    render,
  });
})();
