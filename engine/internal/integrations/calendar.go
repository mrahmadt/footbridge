package integrations

import (
	"context"
	"regexp"
	"sort"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/identity"
	"github.com/mrahmadt/footbridge/engine/internal/native"
	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

// Recurrence describes a repeating schedule.
type Recurrence struct {
	Frequency    string   `json:"frequency" jsonschema:"daily, weekly, monthly, or yearly."`
	Interval     int      `json:"interval,omitempty" jsonschema:"Repeat every N periods (1-999, default 1)."`
	Count        int      `json:"count,omitempty" jsonschema:"Stop after this many occurrences. Do not combine with end_date."`
	EndDate      string   `json:"end_date,omitempty" jsonschema:"Stop repeating after this date or time."`
	DaysOfWeek   []string `json:"days_of_week,omitempty" jsonschema:"Weekdays as mon..sun, optionally prefixed by a week number such as 1mon or -1fri (last Friday)."`
	DaysOfMonth  []int    `json:"days_of_month,omitempty" jsonschema:"Days of the month, 1-31 or -1..-31 counted from the end."`
	MonthsOfYear []int    `json:"months_of_year,omitempty" jsonschema:"Months 1-12 for yearly rules."`
	SetPositions []int    `json:"set_positions,omitempty" jsonschema:"Positions within the set of matches, for example -1 for the last."`
}

var weekdayPattern = regexp.MustCompile(`^(-?[1-9][0-9]?)?(mon|tue|wed|thu|fri|sat|sun)$`)

func (d *Deps) recurrence(r *Recurrence) (map[string]any, error) {
	if r == nil {
		return nil, nil
	}
	switch r.Frequency {
	case "daily", "weekly", "monthly", "yearly":
	default:
		return nil, tools.Invalid("recurrence.frequency must be daily, weekly, monthly, or yearly")
	}
	if r.Interval < 0 || r.Interval > 999 {
		return nil, tools.Invalid("recurrence.interval must be between 1 and 999")
	}
	if r.Count < 0 || r.Count > 10000 {
		return nil, tools.Invalid("recurrence.count must be between 1 and 10000")
	}
	if r.Count > 0 && r.EndDate != "" {
		return nil, tools.Invalid("recurrence may have count or end_date, not both")
	}
	if len(r.DaysOfWeek) > 31 || len(r.DaysOfMonth) > 62 || len(r.MonthsOfYear) > 12 || len(r.SetPositions) > 31 {
		return nil, tools.Invalid("recurrence has too many values")
	}
	for _, day := range r.DaysOfWeek {
		if !weekdayPattern.MatchString(day) {
			return nil, tools.Invalid("recurrence.days_of_week values must look like mon, 2tue, or -1fri")
		}
	}
	out := map[string]any{"frequency": r.Frequency}
	set(out, "interval", r.Interval)
	set(out, "count", r.Count)
	end, err := d.instant("recurrence.end_date", r.EndDate)
	if err != nil {
		return nil, err
	}
	set(out, "end_date", end)
	set(out, "days_of_week", r.DaysOfWeek)
	if len(r.DaysOfMonth) > 0 {
		out["days_of_month"] = r.DaysOfMonth
	}
	if len(r.MonthsOfYear) > 0 {
		out["months_of_year"] = r.MonthsOfYear
	}
	if len(r.SetPositions) > 0 {
		out["set_positions"] = r.SetPositions
	}
	return out, nil
}

const (
	scopeThis   = "this_occurrence"
	scopeFuture = "this_and_future"
	scopeAll    = "all_occurrences"
)

var scopeEnum = []string{scopeThis, scopeFuture, scopeAll}

type eventTarget struct {
	EventID         string `json:"event_id" jsonschema:"Event identifier from calendar_search_events."`
	OccurrenceStart string `json:"occurrence_start,omitempty" jsonschema:"Start time of the specific occurrence of a recurring event, as returned in search results. Required for this_occurrence and this_and_future on recurring events."`
	Scope           string `json:"scope,omitempty" jsonschema:"For recurring events: this_occurrence, this_and_future, or all_occurrences. Required when the event repeats."`
}

func (d *Deps) targetParams(t eventTarget) (map[string]any, error) {
	if _, err := tools.RequireText("event_id", t.EventID, 500); err != nil {
		return nil, err
	}
	params := map[string]any{"event_id": t.EventID}
	occurrence, err := d.instant("occurrence_start", t.OccurrenceStart)
	if err != nil {
		return nil, err
	}
	set(params, "occurrence_start", occurrence)
	set(params, "scope", t.Scope)
	return params, nil
}

type eventFields struct {
	Title               string      `json:"title,omitempty" jsonschema:"Event title."`
	CalendarID          string      `json:"calendar_id,omitempty" jsonschema:"Calendar identifier from calendar_list_calendars."`
	Location            string      `json:"location,omitempty" jsonschema:"Location text."`
	Notes               string      `json:"notes,omitempty" jsonschema:"Event notes."`
	URL                 string      `json:"url,omitempty" jsonschema:"Event URL."`
	Availability        string      `json:"availability,omitempty" jsonschema:"busy, free, tentative, or unavailable."`
	AlarmsMinutesBefore []int       `json:"alarms_minutes_before,omitempty" jsonschema:"Alert times in minutes before the start (replaces existing alerts)."`
	Recurrence          *Recurrence `json:"recurrence,omitempty" jsonschema:"Repeat rule (replaces any existing rule)."`
}

type eventTiming struct {
	Start    string `json:"start,omitempty" jsonschema:"Start time (RFC 3339 or local YYYY-MM-DDTHH:MM). For all-day events use YYYY-MM-DD."`
	End      string `json:"end,omitempty" jsonschema:"End time. For all-day events, the last day (inclusive) as YYYY-MM-DD. Defaults to one hour after start, or the start day."`
	AllDay   *bool  `json:"all_day,omitempty" jsonschema:"Whether the event lasts all day."`
	TimeZone string `json:"time_zone,omitempty" jsonschema:"IANA time zone such as Europe/Berlin; defaults to the Mac's time zone."`
}

func (d *Deps) applyTiming(params map[string]any, t eventTiming, allDayKnown bool) error {
	allDay := t.AllDay != nil && *t.AllDay
	set(params, "all_day", t.AllDay)
	if t.TimeZone != "" {
		if _, err := time.LoadLocation(t.TimeZone); err != nil {
			return tools.Invalid("time_zone is not a known IANA time zone")
		}
		params["time_zone"] = t.TimeZone
	}
	normalize := d.instant
	if allDay {
		normalize = func(field, value string) (string, error) { return dateOnly(field, value) }
	} else if !allDayKnown {
		normalize = d.dateOrInstant
	}
	start, err := normalize("start", t.Start)
	if err != nil {
		return err
	}
	end, err := normalize("end", t.End)
	if err != nil {
		return err
	}
	set(params, "start", start)
	set(params, "end", end)
	return nil
}

func (d *Deps) applyEventFields(params map[string]any, f eventFields) error {
	if err := boundAll(map[string]string{"title": f.Title, "location": f.Location, "url": f.URL, "calendar_id": f.CalendarID}, 2000); err != nil {
		return err
	}
	if err := tools.BoundText("notes", f.Notes, 100000); err != nil {
		return err
	}
	if len(f.AlarmsMinutesBefore) > 10 {
		return tools.Invalid("at most 10 alerts are allowed")
	}
	for _, minutes := range f.AlarmsMinutesBefore {
		if minutes < 0 || minutes > 40320 {
			return tools.Invalid("alarms_minutes_before values must be between 0 and 40320")
		}
	}
	set(params, "title", f.Title)
	set(params, "calendar_id", f.CalendarID)
	set(params, "location", f.Location)
	set(params, "notes", f.Notes)
	set(params, "url", f.URL)
	set(params, "availability", f.Availability)
	if f.AlarmsMinutesBefore != nil {
		params["alarms_minutes_before"] = f.AlarmsMinutesBefore
	}
	rule, err := d.recurrence(f.Recurrence)
	if err != nil {
		return err
	}
	set(params, "recurrence", rule)
	return nil
}

type searchEventsInput struct {
	Start       string   `json:"start" jsonschema:"Start of the search window (RFC 3339 or YYYY-MM-DD)."`
	End         string   `json:"end" jsonschema:"End of the search window; at most 366 days after start."`
	Query       string   `json:"query,omitempty" jsonschema:"Optional text matched against title, location, and notes."`
	CalendarIDs []string `json:"calendar_ids,omitempty" jsonschema:"Optional calendar identifiers; omit for all calendars."`
	Page
}

type createEventInput struct {
	Title string `json:"title" jsonschema:"Event title."`
	eventTiming
	eventFields
}

type updateEventInput struct {
	eventTarget
	eventTiming
	eventFields
	Clear []string `json:"clear,omitempty" jsonschema:"Fields to remove: location, notes, url, recurrence, alarms."`
}

type rescheduleEventInput struct {
	eventTarget
	eventTiming
}

type openEventInput struct {
	EventID         string `json:"event_id" jsonschema:"Event identifier."`
	OccurrenceStart string `json:"occurrence_start,omitempty" jsonschema:"Occurrence start for recurring events."`
}

type availabilityInput struct {
	Start                string   `json:"start" jsonschema:"Start of the window to search."`
	End                  string   `json:"end" jsonschema:"End of the window; at most 62 days after start."`
	DurationMinutes      int      `json:"duration_minutes" jsonschema:"Required length of free time in minutes (5-1440)."`
	CalendarIDs          []string `json:"calendar_ids,omitempty" jsonschema:"Calendars that count as busy; omit for all calendars."`
	DayStart             string   `json:"day_start,omitempty" jsonschema:"Earliest local time of day as HH:MM (default 09:00)."`
	DayEnd               string   `json:"day_end,omitempty" jsonschema:"Latest local time of day as HH:MM (default 17:00)."`
	IncludeWeekends      bool     `json:"include_weekends,omitempty" jsonschema:"Include Saturdays and Sundays."`
	TentativeIsAvailable bool     `json:"tentative_is_available,omitempty" jsonschema:"Treat tentative events as free time."`
	MaxSlots             int      `json:"max_slots,omitempty" jsonschema:"Maximum free ranges to return (1-100, default 20)."`
}

var availabilityEnum = []string{"busy", "free", "tentative", "unavailable"}

func calendarTools(d *Deps) []*tools.Tool {
	ekTimeout := native.WithTimeout(30 * time.Second)
	return []*tools.Tool{
		tools.New(tools.Spec{
			Name: "calendar_list_calendars", Integration: identity.Calendar, Title: "List calendars",
			Description: "List event calendars with their account, color, and whether they can be modified.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, _ struct{}) (any, error) {
			return d.call(ctx, "calendar.list_calendars", map[string]any{}, ekTimeout)
		}),
		tools.New(tools.Spec{
			Name: "calendar_search_events", Integration: identity.Calendar, Title: "Search events",
			Description: "Find events in a date window, with recurring events expanded into occurrences. Each result includes event_id and occurrence_start for follow-up changes.",
			ReadOnly:    true, Idempotent: true, UIResource: uiCalendar,
		}, func(ctx context.Context, _ tools.Call, in searchEventsInput) (any, error) {
			params, err := d.window(in.Start, in.End, 366)
			if err != nil {
				return nil, err
			}
			if err := tools.BoundText("query", in.Query, 200); err != nil {
				return nil, err
			}
			set(params, "query", in.Query)
			set(params, "calendar_ids", in.CalendarIDs)
			return d.list(ctx, "calendar_search_events", "calendar.search_events", params, in.Page, 50, 200, ekTimeout)
		}),
		tools.New(tools.Spec{
			Name: "calendar_create_event", Integration: identity.Calendar, Title: "Create event",
			Description: "Create a one-time or recurring event. Uses the default calendar unless calendar_id is given.",
			UIResource:  uiCalendar, Enums: map[string][]string{"availability": availabilityEnum},
		}, func(ctx context.Context, _ tools.Call, in createEventInput) (any, error) {
			if _, err := tools.RequireText("title", in.Title, 1000); err != nil {
				return nil, err
			}
			if in.Start == "" {
				return nil, tools.Invalid("start is required")
			}
			params := map[string]any{}
			if err := d.applyEventFields(params, in.eventFields); err != nil {
				return nil, err
			}
			params["title"] = in.Title
			if err := d.applyTiming(params, in.eventTiming, true); err != nil {
				return nil, err
			}
			return d.call(ctx, "calendar.create_event", params, ekTimeout, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "calendar_update_event", Integration: identity.Calendar, Title: "Update event",
			Description: "Change an event's details. Recurring events require scope: this_occurrence, this_and_future, or all_occurrences.",
			UIResource:  uiCalendar, Enums: map[string][]string{"availability": availabilityEnum, "scope": scopeEnum, "clear": {"location", "notes", "url", "recurrence", "alarms"}},
		}, func(ctx context.Context, _ tools.Call, in updateEventInput) (any, error) {
			params, err := d.targetParams(in.eventTarget)
			if err != nil {
				return nil, err
			}
			if err := d.applyEventFields(params, in.eventFields); err != nil {
				return nil, err
			}
			if err := d.applyTiming(params, in.eventTiming, in.AllDay != nil); err != nil {
				return nil, err
			}
			if err := checkClear(in.Clear, "location", "notes", "url", "recurrence", "alarms"); err != nil {
				return nil, err
			}
			set(params, "clear", in.Clear)
			return d.call(ctx, "calendar.update_event", params, ekTimeout)
		}),
		tools.New(tools.Spec{
			Name: "calendar_reschedule_event", Integration: identity.Calendar, Title: "Reschedule event",
			Description: "Move an event to a new start and end time. Recurring events require scope; all_occurrences shifts the whole series by the same amount.",
			UIResource:  uiCalendar, Enums: map[string][]string{"scope": scopeEnum},
		}, func(ctx context.Context, _ tools.Call, in rescheduleEventInput) (any, error) {
			if in.Start == "" && in.End == "" {
				return nil, tools.Invalid("start or end is required")
			}
			params, err := d.targetParams(in.eventTarget)
			if err != nil {
				return nil, err
			}
			if err := d.applyTiming(params, in.eventTiming, in.AllDay != nil); err != nil {
				return nil, err
			}
			return d.call(ctx, "calendar.update_event", params, ekTimeout)
		}),
		tools.New(tools.Spec{
			Name: "calendar_cancel_event", Integration: identity.Calendar, Title: "Delete event",
			Description: "Permanently delete an event, one occurrence, or this and future occurrences. Recurring events require scope. This cannot be undone and may notify attendees.",
			Destructive: true, Enums: map[string][]string{"scope": scopeEnum},
		}, func(ctx context.Context, _ tools.Call, in eventTarget) (any, error) {
			params, err := d.targetParams(in)
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "calendar.cancel_event", params, ekTimeout, native.NonIdempotent())
		}),
		tools.New(tools.Spec{
			Name: "calendar_open_event", Integration: identity.Calendar, Title: "Open event in Calendar",
			Description: "Show an event in the Calendar app on the Mac.",
			Idempotent:  true,
		}, func(ctx context.Context, _ tools.Call, in openEventInput) (any, error) {
			params, err := d.targetParams(eventTarget{EventID: in.EventID, OccurrenceStart: in.OccurrenceStart})
			if err != nil {
				return nil, err
			}
			return d.call(ctx, "calendar.open_event", params, ekTimeout)
		}),
		tools.New(tools.Spec{
			Name: "calendar_find_available_times", Integration: identity.Calendar, Title: "Find free time",
			Description: "Find free time ranges of at least duration_minutes within working hours, treating busy, tentative, and unavailable events as busy. Declined and cancelled events and events marked free are ignored.",
			ReadOnly:    true, Idempotent: true,
		}, func(ctx context.Context, _ tools.Call, in availabilityInput) (any, error) {
			params, err := d.window(in.Start, in.End, 62)
			if err != nil {
				return nil, err
			}
			opts, err := d.slotOptions(in)
			if err != nil {
				return nil, err
			}
			set(params, "calendar_ids", in.CalendarIDs)
			var out struct {
				Items []busyInterval `json:"items"`
			}
			if err := d.Bridge.Call(ctx, "calendar.busy_intervals", params, &out, ekTimeout); err != nil {
				return nil, err
			}
			start, _ := time.Parse(time.RFC3339, params["start"].(string))
			end, _ := time.Parse(time.RFC3339, params["end"].(string))
			slots, truncated := freeSlots(out.Items, start, end, opts)
			return map[string]any{"slots": slots, "truncated": truncated, "time_zone": d.Location.String()}, nil
		}),
	}
}

func (d *Deps) window(rawStart, rawEnd string, maxDays int) (map[string]any, error) {
	if rawStart == "" || rawEnd == "" {
		return nil, tools.Invalid("start and end are required")
	}
	start, err := tools.ParseTime("start", rawStart, d.Location)
	if err != nil {
		return nil, err
	}
	end, err := tools.ParseTime("end", rawEnd, d.Location)
	if err != nil {
		return nil, err
	}
	if len(rawEnd) == 10 {
		end = end.AddDate(0, 0, 1)
	}
	if !end.After(start) {
		return nil, tools.Invalid("end must be after start")
	}
	if end.Sub(start) > time.Duration(maxDays)*24*time.Hour {
		return nil, tools.Invalid("the window may not exceed %d days", maxDays)
	}
	return map[string]any{"start": start.Format(time.RFC3339), "end": end.Format(time.RFC3339)}, nil
}

type busyInterval struct {
	Start        string `json:"start"`
	End          string `json:"end"`
	AllDay       bool   `json:"all_day"`
	Availability string `json:"availability"`
	Status       string `json:"status"`
}

type slotOptions struct {
	duration         time.Duration
	dayStart, dayEnd int // minutes after midnight
	weekends         bool
	tentativeFree    bool
	max              int
	loc              *time.Location
}

// Slot is a free time range.
type Slot struct {
	Start           string `json:"start"`
	End             string `json:"end"`
	DurationMinutes int    `json:"duration_minutes"`
}

func (d *Deps) slotOptions(in availabilityInput) (slotOptions, error) {
	if in.DurationMinutes < 5 || in.DurationMinutes > 1440 {
		return slotOptions{}, tools.Invalid("duration_minutes must be between 5 and 1440")
	}
	parse := func(field, value, def string) (int, error) {
		if value == "" {
			value = def
		}
		t, err := time.Parse("15:04", value)
		if err != nil {
			return 0, tools.Invalid("%s must be HH:MM", field)
		}
		return t.Hour()*60 + t.Minute(), nil
	}
	dayStart, err := parse("day_start", in.DayStart, "09:00")
	if err != nil {
		return slotOptions{}, err
	}
	dayEnd, err := parse("day_end", in.DayEnd, "17:00")
	if err != nil {
		return slotOptions{}, err
	}
	if in.DayEnd == "24:00" {
		dayEnd = 24 * 60
	}
	if dayEnd <= dayStart {
		return slotOptions{}, tools.Invalid("day_end must be after day_start")
	}
	max, err := tools.Limit(in.MaxSlots, 20, 100)
	if err != nil {
		return slotOptions{}, tools.Invalid("max_slots must be between 1 and 100")
	}
	return slotOptions{
		duration: time.Duration(in.DurationMinutes) * time.Minute, dayStart: dayStart, dayEnd: dayEnd,
		weekends: in.IncludeWeekends, tentativeFree: in.TentativeIsAvailable, max: max, loc: d.Location,
	}, nil
}

type interval struct{ start, end time.Time }

// freeSlots subtracts busy events from daily working windows.
func freeSlots(events []busyInterval, from, to time.Time, opts slotOptions) ([]Slot, bool) {
	var busy []interval
	for _, event := range events {
		switch event.Availability {
		case "free":
			continue
		case "tentative":
			if opts.tentativeFree {
				continue
			}
		case "not_supported":
			if event.AllDay {
				continue
			}
		}
		if event.Status == "canceled" {
			continue
		}
		start, err1 := time.Parse(time.RFC3339, event.Start)
		end, err2 := time.Parse(time.RFC3339, event.End)
		if err1 != nil || err2 != nil || !end.After(start) {
			continue
		}
		busy = append(busy, interval{start, end})
	}
	sort.Slice(busy, func(i, j int) bool { return busy[i].start.Before(busy[j].start) })
	var merged []interval
	for _, b := range busy {
		if n := len(merged); n > 0 && !b.start.After(merged[n-1].end) {
			if b.end.After(merged[n-1].end) {
				merged[n-1].end = b.end
			}
			continue
		}
		merged = append(merged, b)
	}

	slots := []Slot{}
	local := from.In(opts.loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, opts.loc)
	for ; day.Before(to); day = day.AddDate(0, 0, 1) {
		if !opts.weekends && (day.Weekday() == time.Saturday || day.Weekday() == time.Sunday) {
			continue
		}
		windowStart := time.Date(day.Year(), day.Month(), day.Day(), opts.dayStart/60, opts.dayStart%60, 0, 0, opts.loc)
		windowEnd := time.Date(day.Year(), day.Month(), day.Day(), opts.dayEnd/60, opts.dayEnd%60, 0, 0, opts.loc)
		if windowStart.Before(from) {
			windowStart = from
		}
		if windowEnd.After(to) {
			windowEnd = to
		}
		cursor := windowStart
		for _, b := range merged {
			if !b.end.After(cursor) {
				continue
			}
			if !b.start.Before(windowEnd) {
				break
			}
			if b.start.After(cursor) && b.start.Sub(cursor) >= opts.duration {
				slots = append(slots, newSlot(cursor, b.start))
				if len(slots) > opts.max {
					return slots[:opts.max], true
				}
			}
			if b.end.After(cursor) {
				cursor = b.end
			}
		}
		if windowEnd.Sub(cursor) >= opts.duration {
			slots = append(slots, newSlot(cursor, windowEnd))
			if len(slots) > opts.max {
				return slots[:opts.max], true
			}
		}
	}
	return slots, false
}

func newSlot(start, end time.Time) Slot {
	return Slot{Start: start.Format(time.RFC3339), End: end.Format(time.RFC3339), DurationMinutes: int(end.Sub(start) / time.Minute)}
}
