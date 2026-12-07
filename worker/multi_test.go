package main

import (
	"errors"
	"strings"
	"testing"

	"leafen.org/leafen/sdk/app/go/leafen"
)

// ---- several calendars ----

func TestEventsFromEachCalendarNameTheirAccount(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	w.google.put(timed("Dentist", "2026-12-08T12:00:00-07:00", "2026-12-08T13:00:00-07:00"))
	work.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.sync()
	dentist, standup := w.store.byName("Dentist"), w.store.byName("Standup")
	if dentist.Values.Account != "c1" || standup.Values.Account != "c2" {
		t.Fatalf("accounts are %q and %q", dentist.Values.Account, standup.Values.Account)
	}
	// The first calendar keeps bare IDs (as before 0.3.0); others name theirs.
	if strings.Contains(dentist.GoogleID, ":") || !strings.HasPrefix(standup.GoogleID, "c2:") {
		t.Errorf("Google IDs are %q and %q", dentist.GoogleID, standup.GoogleID)
	}
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 {
		t.Errorf("an idle sync did work: %+v", stats)
	}
}

func TestNewRowGoesToItsAccount(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	w.store.Add(Values{Name: "No account", Start: "2026-12-09T10:00:00-07:00"}, "", "", "")
	w.store.Add(Values{Name: "Work call", Start: "2026-12-09T11:00:00-07:00", Account: "c2"}, "", "", "")
	w.sync()
	if len(w.google.live()) != 1 || w.google.live()[0].Summary != "No account" {
		t.Errorf("the first calendar has %v", w.google.live())
	}
	if len(work.google.live()) != 1 || work.google.live()[0].Summary != "Work call" {
		t.Errorf("the second calendar has %v", work.google.live())
	}
	if account := w.store.byName("No account").Values.Account; account != "c1" {
		t.Errorf("a row without an Account got %q, want the first calendar", account)
	}
	w.sync()
	w.google.calls, work.google.calls = nil, nil
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 || len(work.google.calls) != 1 {
		t.Errorf("an idle sync did work: %+v, %v", stats, work.google.calls)
	}
}

func TestChangingAccountMovesTheEvent(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	w.google.meetNow, work.google.meetNow = true, true
	id, _ := w.store.Add(Values{Name: "Review", Start: "2026-12-10T10:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	w.sync()
	row := w.store.rows[id]
	oldID, oldLink := row.GoogleID, row.Values.MeetLink
	if oldLink == "" {
		t.Fatal("no Meet link before the move")
	}
	w.store.edit(id, func(v *Values) { v.Account = "c2" })
	w.sync()
	if len(w.google.live()) != 0 {
		t.Errorf("the old calendar still has %v", w.google.live())
	}
	moved := work.google.live()
	if len(moved) != 1 || moved[0].Summary != "Review" {
		t.Fatalf("the new calendar has %v", moved)
	}
	if row.GoogleID != "c2:"+moved[0].ID || row.GoogleID == oldID {
		t.Errorf("the row points at %q", row.GoogleID)
	}
	if row.Values.MeetLink == "" || row.Values.MeetLink == oldLink {
		t.Errorf("the moved event's Meet link is %q (was %q)", row.Values.MeetLink, oldLink)
	}
	// The old calendar's delete comes back in its list: the row stays.
	w.sync()
	w.sync()
	if w.store.rows[id] == nil || w.store.trashed[id] {
		t.Fatal("the moved row was trashed")
	}
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle+stats.Trashed+stats.Deleted != 0 {
		t.Errorf("a settled move keeps syncing: %+v", stats)
	}
}

func TestCancelledRowDeletesInItsCalendar(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	work.google.put(timed("Offsite", "2026-12-11T09:00:00-07:00", "2026-12-11T17:00:00-07:00"))
	w.sync()
	row := w.store.byName("Offsite")
	w.store.edit(row.ID, func(v *Values) { v.Status = statusCancelled })
	w.sync()
	if len(work.google.live()) != 0 || !w.store.trashed[row.ID] {
		t.Errorf("Google still has %v; trashed %v", work.google.live(), w.store.trashed[row.ID])
	}
}

func TestOneCalendarFailingLeavesTheOthers(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	w.allowFail = true
	work.google.fail = errLogin
	w.google.put(timed("Dentist", "2026-12-08T12:00:00-07:00", "2026-12-08T13:00:00-07:00"))
	w.store.Add(Values{Name: "Work call", Start: "2026-12-09T11:00:00-07:00", Account: "c2"}, "", "", "")
	w.store.Add(Values{Name: "Gym", Start: "2026-12-09T18:00:00-07:00", Account: "c1"}, "", "", "")
	w.sync()
	if !errors.Is(w.last.Calendars[1].Failed, errLogin) || w.last.Calendars[0].Failed != nil {
		t.Fatalf("failures: %v, %v", w.last.Calendars[0].Failed, w.last.Calendars[1].Failed)
	}
	if w.store.byName("Dentist") == nil || w.store.byName("Gym").GoogleID == "" {
		t.Error("the working calendar did not sync")
	}
	if w.store.byName("Work call").GoogleID != "" || len(work.google.calls) != 1 {
		t.Errorf("the failed calendar was still used: %v", work.google.calls)
	}
	// Signed in again: it catches up.
	work.google.fail = nil
	w.sync()
	if w.store.byName("Work call").GoogleID == "" {
		t.Error("the calendar did not catch up")
	}
}

func TestRemovedCalendarLeavesItsRowsAlone(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	work.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.sync()
	row := w.store.byName("Standup")
	work.off = true
	w.store.edit(row.ID, func(v *Values) { v.Name = "Standup (old)" })
	w.sync()
	if len(w.google.live()) != 0 {
		t.Errorf("the row went to the first calendar: %v", w.google.live())
	}
	if w.store.trashed[row.ID] || !strings.HasPrefix(row.GoogleID, "c2:") {
		t.Errorf("the row was changed: trashed %v, %q", w.store.trashed[row.ID], row.GoogleID)
	}
}

func TestUnknownAccountIsReportedNotSent(t *testing.T) {
	w := newWorld(t)
	id, _ := w.store.Add(Values{Name: "Mystery", Start: "2026-12-09T10:00:00-07:00"}, "", "", "")
	w.store.rows[id].AccountUnknown = "🎉 Party"
	stats := w.sync()
	if len(w.google.live()) != 0 || len(stats.Problems) != 1 || !strings.Contains(stats.Problems[0], "Party") {
		t.Errorf("Google has %v; problems %v", w.google.live(), stats.Problems)
	}
}

func TestRowsFromBeforeAccountsGetTagged(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.sync()
	// As a row synced by 0.2: no Account.
	row := w.store.byName("Standup")
	row.Values.Account = ""
	w.google.calls = nil
	stats := w.sync()
	if row.Values.Account != "c1" {
		t.Errorf("the old row's Account is %q", row.Values.Account)
	}
	if stats.ToGoogle != 0 || strings.Join(w.google.calls, ",") != "list" {
		t.Errorf("tagging called Google: %+v %v", stats, w.google.calls)
	}
}

func TestSameEventInTwoCalendarsIsTwoRows(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	invite := timed("All hands", "2026-12-12T10:00:00-07:00", "2026-12-12T11:00:00-07:00")
	invite.ID = "shared1"
	w.google.put(invite)
	work.google.put(invite)
	w.sync()
	count := 0
	for _, row := range w.store.rows {
		if row.Values.Name == "All hands" {
			count++
		}
	}
	if count != 2 {
		t.Errorf("%d rows for an event in two calendars, want 2", count)
	}
}

func TestNoAccountColumnKeepsRowsWhereTheyAre(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	work.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.store.Add(Values{Name: "New", Start: "2026-12-09T10:00:00-07:00"}, "", "", "")
	w.syncWith(func(engine *Engine) { engine.NoAccount = true })
	row := w.store.byName("Standup")
	w.store.edit(row.ID, func(v *Values) { v.Name = "Standup!" })
	w.syncWith(func(engine *Engine) { engine.NoAccount = true })
	if live := work.google.live(); len(live) != 1 || live[0].Summary != "Standup!" {
		t.Errorf("the second calendar has %v", live)
	}
	if live := w.google.live(); len(live) != 1 || live[0].Summary != "New" {
		t.Errorf("the first calendar has %v", live)
	}
}

func TestEventWithGuestsIsNotMoved(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	meeting := timed("Board call", "2026-12-10T10:00:00-07:00", "2026-12-10T11:00:00-07:00")
	meeting.Attendees = []Attendee{{Email: "me@example.com", Self: true}, {Email: "board@example.com"}}
	w.google.put(meeting)
	w.sync()
	row := w.store.byName("Board call")
	w.store.edit(row.ID, func(v *Values) { v.Account = "c2"; v.Location = "Room 9" })
	stats := w.sync()
	if len(stats.Notices) != 1 || !strings.Contains(stats.Notices[0], "Board call") {
		t.Fatalf("notices %v", stats.Notices)
	}
	if row.Values.Account != "c1" || len(work.google.live()) != 0 || len(w.google.live()) != 1 {
		t.Fatalf("Account %q; calendars have %d and %d events", row.Values.Account, len(w.google.live()), len(work.google.live()))
	}
	// The other change still goes, to the calendar the event is in.
	w.sync()
	if live := w.google.live(); live[0].Location != "Room 9" || len(live[0].Attendees) != 2 {
		t.Errorf("Google has %+v", live[0])
	}
	if stats := w.sync(); len(stats.Notices) != 0 {
		t.Errorf("the notice repeats: %v", stats.Notices)
	}
}

func TestEventWithOnlyARoomMoves(t *testing.T) {
	w := newWorld(t)
	work := w.addCalendar("c2")
	solo := timed("Focus block", "2026-12-10T13:00:00-07:00", "2026-12-10T14:00:00-07:00")
	solo.Attendees = []Attendee{{Email: "me@example.com", Self: true}, {Email: "room-4@resource.example.com", Resource: true}}
	w.google.put(solo)
	w.sync()
	row := w.store.byName("Focus block")
	w.store.edit(row.ID, func(v *Values) { v.Account = "c2" })
	w.sync()
	if len(work.google.live()) != 1 || len(w.google.live()) != 0 {
		t.Errorf("the event did not move: %d and %d", len(w.google.live()), len(work.google.live()))
	}
}

// ---- settings ----

func TestNormalCalendars(t *testing.T) {
	entries := normalCalendars([]CalendarEntry{
		{Login: "google", CalendarID: "me@gmail.com", Name: " 🏠  Personal "},
		{Login: "google2", CalendarID: "me@work.com", Name: "💼 Work, Inc"},
		{Login: "google", CalendarID: "me@gmail.com", Name: "again"},
		{Login: "google9", CalendarID: "x@y.com", Name: "bad login"},
		{Login: "google", CalendarID: " ", Name: "no calendar"},
	})
	if len(entries) != 2 {
		t.Fatalf("kept %+v", entries)
	}
	if entries[0].Name != "🏠 Personal" || entries[1].Name != "💼 Work Inc" {
		t.Errorf("names %q, %q", entries[0].Name, entries[1].Name)
	}
	if entries[0].Key != calendarKey("google", "me@gmail.com") || entries[0].Key == entries[1].Key || len(entries[0].Key) != 10 {
		t.Errorf("keys %q, %q", entries[0].Key, entries[1].Key)
	}
	many := []CalendarEntry{}
	for index := range 30 {
		many = append(many, CalendarEntry{Login: "google", CalendarID: strings.Repeat("x", index+1)})
	}
	if len(normalCalendars(many)) != maxCalendars {
		t.Errorf("more than %d calendars kept", maxCalendars)
	}
}

func TestUpgradeKeepsTheOneCalendarsTokens(t *testing.T) {
	settings := Settings{CalendarID: "primary", TimeZone: "America/Phoenix"}
	state := State{CalendarID: "primary", SyncToken: "tok", Cutoff: "2026-11-01", LastRun: "2026-12-07T10:00:00Z"}
	if !upgrade(&settings, &state) {
		t.Fatal("did not upgrade")
	}
	if len(settings.Calendars) != 1 || settings.Calendars[0].Login != "google" || settings.CalendarID != "" {
		t.Fatalf("settings %+v", settings)
	}
	key := settings.Calendars[0].Key
	moved := state.Calendars[key]
	if moved == nil || moved.SyncToken != "tok" || moved.Cutoff != "2026-11-01" || state.PlainKey != key || state.SyncToken != "" {
		t.Errorf("state %+v, calendar %+v", state, moved)
	}
	if upgrade(&settings, &state) {
		t.Error("upgraded twice")
	}
}

func TestAccountOptions(t *testing.T) {
	work := CalendarEntry{Key: "aaaa", Name: "💼 Work"}
	home := CalendarEntry{Key: "bbbb", Name: "🏠 Home"}
	fresh := CalendarEntry{Key: "cccc", Name: "🧾 Clients"}
	column := leafen.Column{ID: "p1", Name: "Account", Type: "select", Config: map[string]any{"options": []any{
		map[string]any{"id": "gcal-aaaa", "name": "🏢 Office"}, // renamed in Leafen
		map[string]any{"id": "x1", "name": "🏠 Home"},          // made by hand before the calendar
		map[string]any{"id": "x2", "name": "🎉 Party"},
		map[string]any{"id": "gcal-dddd", "name": "📅 Old"}, // a calendar since removed
	}}}
	mapped := newAccounts(column, []CalendarEntry{work, home, fresh})
	for optionID, want := range map[string][2]string{
		"gcal-aaaa": {"aaaa", ""}, "x1": {"bbbb", ""}, "x2": {"", "🎉 Party"}, "gcal-dddd": {"dddd", ""}, "": {"", ""}, "zz": {"", "(a new option)"},
	} {
		if key, unknown := mapped.read(optionID); key != want[0] || unknown != want[1] {
			t.Errorf("%q reads %q, %q; want %q", optionID, key, unknown, want)
		}
	}
	if mapped.nameOf["aaaa"] != "🏢 Office" || mapped.planned["cccc"] != "🧾 Clients" || len(mapped.planned) != 1 {
		t.Errorf("names %v, planned %v", mapped.nameOf, mapped.planned)
	}
	mapped.added("cccc", "🧾 Clients")
	if key, _ := mapped.read("gcal-cccc"); key != "cccc" || len(mapped.planned) != 0 {
		t.Errorf("the made option reads %q", key)
	}
	if _, found := findAccountColumn([]leafen.Column{{Name: "account", Type: "rich_text"}}); found {
		t.Error("a text column was taken for Account")
	}
	if found, ok := findAccountColumn([]leafen.Column{{Name: " Calendar ", Type: "select"}}); !ok || found.Name != " Calendar " {
		t.Error("a select named Calendar was not taken")
	}
}
