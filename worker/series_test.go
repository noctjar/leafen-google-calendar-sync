package main

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---- repeating series: a row for each meeting ----

// The test clock starts 2026-12-07; the window is 2026-11-07 to 2027-03-07.
// "Weekly update" is every Tuesday from 2026-08-11, as in the owner's calendar:
// 17 Tuesdays fall in the window (2026-11-10 to 2027-03-02).
func weekly(w *world) Event {
	series := Event{ID: "weekly", Summary: "Weekly update", Recurrence: []string{"RRULE:FREQ=WEEKLY"},
		Start: EventTime{DateTime: "2026-08-11T09:00:00-07:00", TimeZone: "America/Phoenix"},
		End:   EventTime{DateTime: "2026-08-11T09:30:00-07:00", TimeZone: "America/Phoenix"}}
	w.google.put(series)
	return series
}

func (store *fakeStore) named(name string) []*Row {
	out := []*Row{}
	for _, row := range store.rows {
		if row.Values.Name == name {
			out = append(out, row)
		}
	}
	return out
}

func (store *fakeStore) on(name, day string) *Row {
	for _, row := range store.named(name) {
		if strings.HasPrefix(row.Values.Start, day) {
			return row
		}
	}
	return nil
}

func TestSeriesBecomesARowForEachMeeting(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.sync()
	if got := len(w.store.named("Weekly update")); got != 17 {
		t.Fatalf("%d rows, want 17 (one a Tuesday in the window)", got)
	}
	tomorrow := w.store.on("Weekly update", "2026-12-08")
	if tomorrow == nil || !tomorrow.Values.Repeats || tomorrow.Values.End != "2026-12-08T09:30:00-07:00" {
		t.Fatalf("tomorrow's meeting is %+v", tomorrow)
	}
	if tomorrow.GoogleID != "weekly_20261208T160000Z" {
		t.Errorf("its Google ID is %q", tomorrow.GoogleID)
	}
	for _, day := range []string{"2026-08-11", "2026-11-03", "2027-03-09"} {
		if w.store.on("Weekly update", day) != nil {
			t.Errorf("a meeting outside the window (%s) has a row", day)
		}
	}
	w.google.calls = nil
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle+stats.Trashed != 0 || strings.Join(w.google.calls, ",") != "list" {
		t.Errorf("an idle sync did work: %+v, %v", stats, w.google.calls)
	}
}

func TestWindowMovesOnEachDay(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.sync()
	w.now = w.now.Add(7 * 24 * time.Hour)
	w.sync()
	if w.store.on("Weekly update", "2027-03-09") == nil {
		t.Error("the window did not move on to 2027-03-09")
	}
	if got := len(w.store.named("Weekly update")); got != 18 {
		t.Errorf("%d rows, want 18", got)
	}
	w.google.calls = nil
	w.sync() // the same day: the window has moved already
	if strings.Contains(strings.Join(w.google.calls, ","), "range") {
		t.Errorf("the window moved twice in a day: %v", w.google.calls)
	}
}

func TestEditingOneMeetingChangesOnlyIt(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.sync()
	row := w.store.on("Weekly update", "2026-12-08")
	w.store.edit(row.ID, func(v *Values) { v.Location = "Room 4" })
	w.sync()
	changed, kept := w.google.events["weekly_20261208T160000Z"]
	if !kept || changed.event.Location != "Room 4" || changed.event.RecurringEventID != "weekly" {
		t.Fatalf("Google kept %+v", changed)
	}
	if other := w.store.on("Weekly update", "2026-12-15"); other.Values.Location != "" {
		t.Errorf("another meeting changed: %q", other.Values.Location)
	}
	w.sync()
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 {
		t.Errorf("the change keeps syncing: %+v", stats)
	}
}

func TestCancellingOneMeetingCancelsOnlyIt(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.sync()
	row := w.store.on("Weekly update", "2026-12-15")
	w.store.edit(row.ID, func(v *Values) { v.Status = statusCancelled })
	w.sync()
	if !w.store.trashed[row.ID] {
		t.Error("the cancelled meeting's row was not trashed")
	}
	if found, ok := w.google.events["weekly_20261215T160000Z"]; !ok || found.event.Status != "cancelled" {
		t.Errorf("Google did not cancel that meeting: %+v", found)
	}
	if w.google.events["weekly"].event.Status == "cancelled" {
		t.Fatal("the whole series was deleted")
	}
	w.sync()
	w.sync()
	if got := len(w.store.named("Weekly update")); got != 16 {
		t.Errorf("%d rows, want 16", got)
	}
}

func TestSeriesChangedInGoogleUpdatesItsMeetings(t *testing.T) {
	w := newWorld(t)
	series := weekly(w)
	w.sync()
	series.Summary = "Weekly sync"
	series.Recurrence = []string{"RRULE:FREQ=WEEKLY;UNTIL=20270115"}
	w.google.put(series)
	w.sync()
	if got := len(w.store.named("Weekly sync")); got != 10 {
		t.Errorf("%d renamed rows, want 10 (to 2027-01-12)", got)
	}
	if got := len(w.store.named("Weekly update")); got != 0 {
		t.Errorf("%d rows kept the old name or the cut meetings", got)
	}
}

func TestChangedMeetingInGoogleUpdatesItsRow(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.sync()
	moved, _ := w.google.find("weekly_20261222T160000Z")
	moved.Start.DateTime, moved.End.DateTime = "2026-12-22T11:00:00-07:00", "2026-12-22T11:30:00-07:00"
	w.google.put(moved)
	w.sync()
	row := w.store.on("Weekly update", "2026-12-22")
	if row == nil || row.Values.Start != "2026-12-22T11:00:00-07:00" {
		t.Errorf("the moved meeting's row is %+v", row)
	}
	if got := len(w.store.named("Weekly update")); got != 17 {
		t.Errorf("%d rows, want 17", got)
	}
}

func TestSeriesDeletedInGoogleTrashesItsMeetings(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.sync()
	w.google.remove("weekly")
	w.sync()
	if got := len(w.store.named("Weekly update")); got != 0 {
		t.Errorf("%d rows left, want 0", got)
	}
}

// A series kept as one row by versions before 0.4.0 becomes a row a meeting.
func TestOldSeriesRowIsReplacedByItsMeetings(t *testing.T) {
	w := newWorld(t)
	weekly(w)
	w.cal.SyncToken = "s" + itoa(w.google.seq) // synced before: the list brings nothing
	old := Values{Name: "Weekly update", Start: "2026-08-11T09:00:00-07:00", End: "2026-08-11T09:30:00-07:00", Repeats: true, Status: statusConfirmed}
	id, _ := w.store.Add(old, "weekly", "", fingerprint(old))
	w.store.edit(id, func(v *Values) { v.Location = "edited in Leafen" })
	w.sync()
	if !w.store.trashed[id] {
		t.Error("the old series row was not replaced")
	}
	if got := len(w.store.named("Weekly update")); got != 17 {
		t.Errorf("%d rows, want 17", got)
	}
	if strings.Contains(strings.Join(w.google.calls, ","), "patch") {
		t.Errorf("the old row was pushed to the series: %v", w.google.calls)
	}
}

func TestBigSeriesTakeSeveralRuns(t *testing.T) {
	w := newWorld(t)
	w.google.pageSize = 50
	for _, id := range []string{"daily1", "daily2"} {
		w.google.put(Event{ID: id, Summary: id, Recurrence: []string{"RRULE:FREQ=DAILY"},
			Start: EventTime{DateTime: "2026-01-05T08:00:00-07:00"}, End: EventTime{DateTime: "2026-01-05T08:15:00-07:00"}})
	}
	if !w.sync().More {
		t.Fatal("240 meetings fit in one run")
	}
	w.syncUntilDone()
	for _, id := range []string{"daily1", "daily2"} {
		if got := len(w.store.named(id)); got != 120 {
			t.Errorf("%s has %d rows, want 120 (one a day in the window)", id, got)
		}
	}
}

func TestMovingAMeetingToAnotherCalendar(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	weekly(w)
	w.sync()
	row := w.store.on("Weekly update", "2026-12-08")
	w.store.edit(row.ID, func(v *Values) { v.Account = "c2" })
	w.sync()
	if found := w.google.events["weekly_20261208T160000Z"]; found == nil || found.event.Status != "cancelled" {
		t.Error("the meeting was not taken out of the series")
	}
	if live := work.google.live(); len(live) != 1 || live[0].Summary != "Weekly update" {
		t.Errorf("the other calendar has %v", live)
	}
	w.sync()
	if w.store.trashed[row.ID] || len(w.store.named("Weekly update")) != 17 {
		t.Errorf("rows after the move: trashed %v, %d rows", w.store.trashed[row.ID], len(w.store.named("Weekly update")))
	}
}

func itoa(number int) string { return strconv.Itoa(number) }
