package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"leafen.org/leafen/sdk/app/go/leafen"
)

// ---- a fake Google Calendar ----

type fakeEvent struct {
	event Event
	seq   int
}

type fakeGoogle struct {
	events   map[string]*fakeEvent
	seq      int
	clock    time.Time
	pageSize int
	expired  bool // the next List with a sync token answers 410
	// meetNow makes a Meet link at once; otherwise a Meet stays pending
	// until finishMeets.
	meetNow  bool
	meetAsks []string // the request IDs of Meets asked for
	fail     error    // List answers this (a broken sign-in)
	calls    []string
	nextID   int
}

func newFakeGoogle(clock time.Time) *fakeGoogle {
	return &fakeGoogle{events: map[string]*fakeEvent{}, clock: clock, pageSize: 250}
}

func (google *fakeGoogle) tick() string {
	google.clock = google.clock.Add(time.Minute)
	return google.clock.Format(time.RFC3339)
}

// put adds or changes an event as a person in Google would.
func (google *fakeGoogle) put(event Event) {
	if event.ID == "" {
		google.nextID++
		event.ID = fmt.Sprintf("g%d", google.nextID)
	}
	if event.Status == "" {
		event.Status = "confirmed"
	}
	event.Updated = google.tick()
	event.HTMLLink = "https://calendar.google.com/event?eid=" + event.ID
	google.seq++
	google.events[event.ID] = &fakeEvent{event: event, seq: google.seq}
}

func (google *fakeGoogle) remove(id string) {
	found := google.events[id]
	found.event.Status = "cancelled"
	found.event.Updated = google.tick()
	google.seq++
	found.seq = google.seq
}

func (google *fakeGoogle) List(calendarID, syncToken, pageToken string) (Page, error) {
	google.calls = append(google.calls, "list")
	if google.fail != nil {
		return Page{}, google.fail
	}
	if syncToken != "" && google.expired {
		google.expired = false
		return Page{}, errSyncExpired
	}
	since := 0
	if syncToken != "" {
		since, _ = strconv.Atoi(strings.TrimPrefix(syncToken, "s"))
	}
	changed := []Event{}
	for _, item := range google.events {
		if item.seq > since {
			if syncToken == "" && item.event.Status == "cancelled" {
				continue
			}
			changed = append(changed, item.event)
		}
	}
	sort.Slice(changed, func(a, b int) bool { return changed[a].ID < changed[b].ID })
	offset := 0
	if pageToken != "" {
		offset, _ = strconv.Atoi(strings.TrimPrefix(pageToken, "p"))
	}
	end := offset + google.pageSize
	if end >= len(changed) {
		return Page{Items: changed[offset:], NextSyncToken: fmt.Sprintf("s%d", google.seq)}, nil
	}
	return Page{Items: changed[offset:end], NextPageToken: fmt.Sprintf("p%d", end)}, nil
}

func eventFromBody(id string, body map[string]any) Event {
	event := Event{ID: id}
	event.Summary, _ = body["summary"].(string)
	event.Location, _ = body["location"].(string)
	event.Description, _ = body["description"].(string)
	event.Status, _ = body["status"].(string)
	event.Start, _ = body["start"].(EventTime)
	event.End, _ = body["end"].(EventTime)
	if extended, ok := body["extendedProperties"].(map[string]any); ok {
		event.Extended.Private, _ = extended["private"].(map[string]string)
	}
	// Google answers a time written without an offset with the offset added.
	for _, at := range []*EventTime{&event.Start, &event.End} {
		if at.DateTime != "" && !strings.ContainsAny(at.DateTime[10:], "Z+-") {
			if zone, err := time.LoadLocation(at.TimeZone); err == nil {
				if parsed, err := time.ParseInLocation("2006-01-02T15:04:05", at.DateTime, zone); err == nil {
					at.DateTime = parsed.Format(time.RFC3339)
				}
			}
		}
	}
	return event
}

// conference makes the Meet a body asks for, as Google does. A body
// without conferenceData keeps the event's Meet.
func (google *fakeGoogle) conference(event *Event, before Event, body map[string]any) {
	event.HangoutLink, event.Conference = before.HangoutLink, before.Conference
	data, ok := body["conferenceData"].(map[string]any)
	if !ok {
		return
	}
	request := data["createRequest"].(map[string]any)
	google.meetAsks = append(google.meetAsks, request["requestId"].(string))
	if event.HangoutLink != "" {
		return
	}
	if google.meetNow {
		event.HangoutLink = "https://meet.google.com/" + event.ID
		return
	}
	pending := &Conference{CreateRequest: &struct {
		Key struct {
			Type string `json:"type"`
		} `json:"conferenceSolutionKey"`
		Status struct {
			Code string `json:"statusCode"`
		} `json:"status"`
	}{}}
	pending.CreateRequest.Key.Type = meetType
	pending.CreateRequest.Status.Code = "pending"
	event.Conference = pending
}

// finishMeets gives every pending Meet its link, as Google does a moment later.
func (google *fakeGoogle) finishMeets() {
	for _, item := range google.events {
		if conference := item.event.Conference; conference != nil && conference.CreateRequest != nil {
			event := item.event
			event.Conference = nil
			event.HangoutLink = "https://meet.google.com/" + event.ID
			google.put(event)
		}
	}
}

func (google *fakeGoogle) Insert(calendarID string, body map[string]any) (Event, error) {
	google.calls = append(google.calls, "insert")
	if body["summary"] == "Bad row" {
		return Event{}, fmt.Errorf("%w: The specified time range is empty.", errRejected)
	}
	google.nextID++
	event := eventFromBody(fmt.Sprintf("g%d", google.nextID), body)
	google.conference(&event, Event{}, body)
	google.put(event)
	return google.events[event.ID].event, nil
}

func (google *fakeGoogle) Patch(calendarID, eventID string, body map[string]any) (Event, error) {
	google.calls = append(google.calls, "patch")
	found, ok := google.find(eventID)
	if !ok || found.Status == "cancelled" {
		return Event{}, errGone
	}
	event := eventFromBody(eventID, body)
	event.Recurrence, event.RecurringEventID, event.Attendees = found.Recurrence, found.RecurringEventID, found.Attendees
	google.conference(&event, found, body)
	google.put(event)
	return google.events[eventID].event, nil
}

func (google *fakeGoogle) Get(calendarID, eventID string) (Event, error) {
	google.calls = append(google.calls, "get")
	found, ok := google.find(eventID)
	if !ok {
		return Event{}, errGone
	}
	return found, nil
}

func (google *fakeGoogle) Delete(calendarID, eventID string) error {
	google.calls = append(google.calls, "delete")
	found, ok := google.find(eventID)
	if !ok {
		return errGone
	}
	if _, stored := google.events[eventID]; !stored {
		google.put(found) // a meeting of a series: kept as a change of its own
	}
	google.remove(eventID)
	return nil
}

func (google *fakeGoogle) live() []Event {
	out := []Event{}
	for _, item := range google.events {
		if item.event.Status != "cancelled" {
			out = append(out, item.event)
		}
	}
	return out
}

// ---- a fake Leafen database ----

type fakeStore struct {
	rows    map[string]*Row
	trashed map[string]bool
	clock   *time.Time
	nextID  int
	pending map[string]func()
	noMeet  bool // no Meet columns: Meet values are not kept, as in Leafen
}

func newFakeStore(clock *time.Time) *fakeStore {
	return &fakeStore{rows: map[string]*Row{}, trashed: map[string]bool{}, clock: clock, pending: map[string]func(){}}
}

func (store *fakeStore) stamp() string {
	*store.clock = store.clock.Add(time.Second)
	return store.clock.Format(time.RFC3339)
}

func (store *fakeStore) All() ([]Row, error) {
	out := []Row{}
	ids := []string{}
	for id := range store.rows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, *store.rows[id])
	}
	return out, nil
}

func (store *fakeStore) Add(values Values, googleID, link, check string) (string, error) {
	store.nextID++
	id := fmt.Sprintf("r%03d", store.nextID)
	if store.noMeet {
		values.Meet, values.MeetLink = false, ""
	}
	stamp := store.stamp()
	store.rows[id] = &Row{ID: id, Values: values, GoogleID: googleID, GoogleLink: link, SyncCheck: check, UpdatedAt: stamp, CreatedAt: stamp}
	return id, nil
}

// duplicate copies a row with all its cells, as Leafen's Duplicate does.
func (store *fakeStore) duplicate(rowID string) string {
	store.nextID++
	id := fmt.Sprintf("r%03d", store.nextID)
	copied := *store.rows[rowID]
	copied.ID = id
	copied.CreatedAt = store.stamp()
	copied.UpdatedAt = copied.CreatedAt
	store.rows[id] = &copied
	return id
}

func (store *fakeStore) Update(rowID string, values *Values, googleID, link, check string) error {
	previous := store.pending[rowID]
	store.pending[rowID] = func() {
		if previous != nil {
			previous()
		}
		row := store.rows[rowID]
		if row == nil {
			return
		}
		if values != nil {
			row.Values = *values
			if store.noMeet {
				row.Values.Meet, row.Values.MeetLink = false, ""
			}
		}
		row.GoogleID, row.SyncCheck = googleID, check
		if link != "" {
			row.GoogleLink = link
		}
		row.UpdatedAt = store.stamp()
	}
	return nil
}

func (store *fakeStore) Trash(rowID string) error {
	delete(store.pending, rowID)
	delete(store.rows, rowID)
	store.trashed[rowID] = true
	return nil
}

func (store *fakeStore) Flush() error {
	ids := []string{}
	for id := range store.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		store.pending[id]()
	}
	store.pending = map[string]func(){}
	return nil
}

// edit changes a row as a person in Leafen would.
func (store *fakeStore) edit(rowID string, change func(*Values)) {
	row := store.rows[rowID]
	change(&row.Values)
	row.UpdatedAt = store.stamp()
}

func (store *fakeStore) byName(name string) *Row {
	for _, row := range store.rows {
		if row.Values.Name == name {
			return row
		}
	}
	return nil
}

// ---- the harness ----

type world struct {
	t      *testing.T
	google *fakeGoogle
	store  *fakeStore
	cal    *CalendarState
	now    time.Time
	noMeet bool
	// more calendars after c1 (w.google, w.cal), and the last run's engine
	more      []*testCalendar
	last      *Engine
	allowFail bool
}

type testCalendar struct {
	key    string
	google *fakeGoogle
	state  *CalendarState
	off    bool // left off the person's list
}

// addCalendar adds a calendar with its own fake Google after c1.
func (w *world) addCalendar(key string) *testCalendar {
	calendar := &testCalendar{key: key, google: newFakeGoogle(w.now), state: &CalendarState{CalendarID: key + "@example.com", TimeZone: "America/Phoenix"}}
	calendar.google.nextID = 100 * (len(w.more) + 1) // distinct event IDs
	w.more = append(w.more, calendar)
	return calendar
}

func newWorld(t *testing.T) *world {
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	w := &world{t: t, now: now, cal: &CalendarState{CalendarID: "primary", TimeZone: "America/Phoenix"}}
	w.google = newFakeGoogle(now)
	w.store = newFakeStore(&w.now)
	return w
}

func (w *world) sync() Stats {
	w.t.Helper()
	return w.syncWith(nil)
}

// syncWith runs once, with change setting up the engine first.
func (w *world) syncWith(change func(*Engine)) Stats {
	w.t.Helper()
	w.now = w.now.Add(5 * time.Minute)
	w.google.clock = w.now
	engine := &Engine{Calendars: []*CalendarSync{{Key: "c1", Google: w.google, State: w.cal}}, PlainKey: "c1",
		Store: w.store, Now: w.now, Budget: engineBudget, NoMeet: w.noMeet}
	for _, calendar := range w.more {
		calendar.google.clock = w.now
		if !calendar.off {
			engine.Calendars = append(engine.Calendars, &CalendarSync{Key: calendar.key, Google: calendar.google, State: calendar.state})
		}
	}
	if change != nil {
		change(engine)
	}
	w.last = engine
	stats, err := engine.Run()
	for _, calendar := range engine.Calendars {
		if calendar.Failed != nil && err == nil && !w.allowFail {
			err = fmt.Errorf("%s: %w", calendar.Key, calendar.Failed)
		}
	}
	if err != nil {
		w.t.Fatalf("sync: %v", err)
	}
	return stats
}

func (w *world) syncUntilDone() {
	w.t.Helper()
	for range 50 {
		if !w.sync().More {
			return
		}
	}
	w.t.Fatal("the sync never finished")
}

func timed(summary, start, end string) Event {
	return Event{Summary: summary, Start: EventTime{DateTime: start, TimeZone: "America/Phoenix"}, End: EventTime{DateTime: end, TimeZone: "America/Phoenix"}}
}

// ---- tests ----

func TestFirstSyncImportsEvents(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.google.put(Event{Summary: "Conference", Start: EventTime{Date: "2026-12-10"}, End: EventTime{Date: "2026-12-12"}})
	w.google.put(Event{Summary: "One day off", Start: EventTime{Date: "2026-12-15"}, End: EventTime{Date: "2026-12-16"}})
	w.google.put(timed("Last year", "2025-12-01T09:00:00-07:00", "2025-12-01T10:00:00-07:00"))
	w.google.put(Event{Summary: "Mom's birthday", EventType: "birthday", Start: EventTime{Date: "2026-12-20"}, End: EventTime{Date: "2026-12-21"}})

	stats := w.sync()
	if stats.FromGoogle != 3 || len(w.store.rows) != 3 {
		t.Fatalf("imported %d rows (%d), want 3", len(w.store.rows), stats.FromGoogle)
	}
	if w.cal.Initial || w.cal.SyncToken == "" {
		t.Fatalf("first sync did not finish: %+v", w.cal)
	}
	conference := w.store.byName("Conference").Values
	if conference.Start != "2026-12-10" || conference.End != "2026-12-11" {
		t.Errorf("all-day range is %s to %s, want 2026-12-10 to 2026-12-11", conference.Start, conference.End)
	}
	if day := w.store.byName("One day off").Values; day.Start != "2026-12-15" || day.End != "" {
		t.Errorf("one-day event is %s to %q", day.Start, day.End)
	}
	for _, skippedName := range []string{"Last year", "Mom's birthday"} {
		if w.store.byName(skippedName) != nil {
			t.Errorf("%q should not be imported", skippedName)
		}
	}
	// Nothing changed: a second run does nothing and sends nothing.
	w.google.calls = nil
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle+stats.Deleted+stats.Trashed != 0 {
		t.Errorf("an idle sync did work: %+v", stats)
	}
	if strings.Join(w.google.calls, ",") != "list" {
		t.Errorf("an idle sync called %v", w.google.calls)
	}
}

func TestLeafenEditGoesToGoogleWithoutEcho(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.sync()
	row := w.store.byName("Standup")
	w.store.edit(row.ID, func(v *Values) { v.Name = "Team standup"; v.Location = "Zoom" })

	stats := w.sync()
	if stats.ToGoogle != 1 {
		t.Fatalf("pushed %d, want 1", stats.ToGoogle)
	}
	event := w.google.events[row.GoogleID].event
	if event.Summary != "Team standup" || event.Location != "Zoom" {
		t.Errorf("Google has %q at %q", event.Summary, event.Location)
	}
	// The next pull sees the app's own change and leaves the row alone.
	before := w.store.rows[row.ID].UpdatedAt
	if stats := w.sync(); stats.FromGoogle != 0 || stats.ToGoogle != 0 {
		t.Errorf("the echo did work: %+v", stats)
	}
	if w.store.rows[row.ID].UpdatedAt != before {
		t.Error("the echo rewrote the row")
	}
}

func TestGoogleEditComesToLeafen(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Standup", "2026-12-08T09:00:00-07:00", "2026-12-08T09:15:00-07:00"))
	w.sync()
	row := w.store.byName("Standup")
	event := w.google.events[row.GoogleID].event
	event.Start.DateTime, event.End.DateTime = "2026-12-08T10:00:00-07:00", "2026-12-08T10:30:00-07:00"
	w.google.put(event)

	if stats := w.sync(); stats.FromGoogle != 1 || stats.ToGoogle != 0 {
		t.Fatalf("stats %+v", stats)
	}
	if got := w.store.rows[row.ID].Values.Start; got != "2026-12-08T10:00:00-07:00" {
		t.Errorf("row starts %s", got)
	}
	if stats := w.sync(); stats.ToGoogle != 0 {
		t.Error("the pulled change bounced back to Google")
	}
}

func TestConflictNewerWins(t *testing.T) {
	t.Run("google newer", func(t *testing.T) {
		w := newWorld(t)
		w.google.put(timed("Lunch", "2026-12-08T12:00:00-07:00", "2026-12-08T13:00:00-07:00"))
		w.sync()
		row := w.store.byName("Lunch")
		w.store.edit(row.ID, func(v *Values) { v.Name = "Lunch (Leafen)" })
		w.google.clock = w.now.Add(time.Minute)
		event := w.google.events[row.GoogleID].event
		event.Summary = "Lunch (Google)"
		w.google.put(event)
		w.sync()
		if got := w.store.rows[row.ID].Values.Name; got != "Lunch (Google)" {
			t.Errorf("row is %q", got)
		}
		if got := w.google.events[row.GoogleID].event.Summary; got != "Lunch (Google)" {
			t.Errorf("Google is %q", got)
		}
	})
	t.Run("leafen newer", func(t *testing.T) {
		w := newWorld(t)
		w.google.put(timed("Lunch", "2026-12-08T12:00:00-07:00", "2026-12-08T13:00:00-07:00"))
		w.sync()
		row := w.store.byName("Lunch")
		event := w.google.events[row.GoogleID].event
		event.Summary = "Lunch (Google)"
		w.google.put(event)
		w.now = w.google.clock.Add(time.Minute)
		w.store.edit(row.ID, func(v *Values) { v.Name = "Lunch (Leafen)" })
		w.sync()
		if got := w.google.events[row.GoogleID].event.Summary; got != "Lunch (Leafen)" {
			t.Errorf("Google is %q", got)
		}
		if got := w.store.rows[row.ID].Values.Name; got != "Lunch (Leafen)" {
			t.Errorf("row is %q", got)
		}
	})
}

func TestNewLeafenRowsGoToGoogle(t *testing.T) {
	w := newWorld(t)
	w.sync()
	timedID, _ := w.store.Add(Values{Name: "Dentist", Start: "2026-12-09T14:00"}, "", "", "")
	allDayID, _ := w.store.Add(Values{Name: "Trip", Start: "2026-12-20", End: "2026-12-22"}, "", "", "")
	w.store.Add(Values{Name: "No date yet"}, "", "", "")
	w.store.Add(Values{Name: "Never mind", Start: "2026-12-09", Status: statusCancelled}, "", "", "")

	stats := w.sync()
	if stats.ToGoogle != 2 {
		t.Fatalf("pushed %d, want 2", stats.ToGoogle)
	}
	dentist := w.google.events[w.store.rows[timedID].GoogleID].event
	if dentist.Start.DateTime != "2026-12-09T14:00:00-07:00" || dentist.End.DateTime != "2026-12-09T15:00:00-07:00" {
		t.Errorf("dentist is %s to %s", dentist.Start.DateTime, dentist.End.DateTime)
	}
	if dentist.Extended.Private["leafenRow"] != timedID {
		t.Error("the event does not name its row")
	}
	trip := w.google.events[w.store.rows[allDayID].GoogleID].event
	if trip.Start.Date != "2026-12-20" || trip.End.Date != "2026-12-23" {
		t.Errorf("trip is %s to %s, want 2026-12-20 to 2026-12-23", trip.Start.Date, trip.End.Date)
	}
	// Google's answer adds an offset to the time: one quiet round settles it.
	w.sync()
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 {
		t.Errorf("the sync keeps working: %+v", stats)
	}
	if len(w.google.live()) != 2 {
		t.Errorf("Google has %d events, want 2", len(w.google.live()))
	}
}

func TestCancelledRowDeletesInGoogle(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Call", "2026-12-08T09:00:00-07:00", "2026-12-08T09:30:00-07:00"))
	w.sync()
	row := w.store.byName("Call")
	w.store.edit(row.ID, func(v *Values) { v.Status = statusCancelled })
	stats := w.sync()
	if stats.Deleted != 1 || len(w.google.live()) != 0 || !w.store.trashed[row.ID] {
		t.Fatalf("stats %+v, google %d live, trashed %v", stats, len(w.google.live()), w.store.trashed[row.ID])
	}
	// The deletion's echo finds no row and does nothing.
	if stats := w.sync(); stats.Trashed != 0 || stats.FromGoogle != 0 {
		t.Errorf("echo did work: %+v", stats)
	}
}

func TestTrashedRowLeavesGoogleAlone(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Board meeting", "2026-12-08T09:00:00-07:00", "2026-12-08T11:00:00-07:00"))
	w.sync()
	w.store.Trash(w.store.byName("Board meeting").ID)
	w.sync()
	if len(w.google.live()) != 1 {
		t.Error("trashing a row deleted the Google event")
	}
}

func TestGoogleDeleteTrashesRow(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Call", "2026-12-08T09:00:00-07:00", "2026-12-08T09:30:00-07:00"))
	w.sync()
	row := w.store.byName("Call")
	w.google.remove(row.GoogleID)
	if stats := w.sync(); stats.Trashed != 1 || !w.store.trashed[row.ID] {
		t.Fatalf("stats %+v", stats)
	}
}

func TestExpiredSyncTokenStartsOverWithoutDoubles(t *testing.T) {
	w := newWorld(t)
	for i := range 5 {
		w.google.put(timed(fmt.Sprintf("Event %d", i), "2026-12-08T09:00:00-07:00", "2026-12-08T09:30:00-07:00"))
	}
	w.sync()
	w.google.expired = true
	w.sync()
	if len(w.store.rows) != 5 {
		t.Errorf("%d rows after starting over, want 5", len(w.store.rows))
	}
}

func TestLargeCalendarFinishesOverSeveralRuns(t *testing.T) {
	w := newWorld(t)
	w.google.pageSize = 50
	for i := range 400 {
		w.google.put(timed(fmt.Sprintf("Event %03d", i), "2026-12-08T09:00:00-07:00", "2026-12-08T09:30:00-07:00"))
	}
	first := w.sync()
	if !first.More || len(w.store.rows) >= 400 {
		t.Fatalf("the first run should stop part way: %+v, %d rows", first, len(w.store.rows))
	}
	w.syncUntilDone()
	if len(w.store.rows) != 400 {
		t.Fatalf("%d rows, want 400", len(w.store.rows))
	}
	names := map[string]bool{}
	for _, row := range w.store.rows {
		if names[row.Values.Name] {
			t.Fatalf("%q imported twice", row.Values.Name)
		}
		names[row.Values.Name] = true
	}
	if w.cal.Initial || w.cal.SyncToken == "" {
		t.Error("the first sync never finished")
	}
}

func TestLostGoogleIDIsRelinked(t *testing.T) {
	w := newWorld(t)
	w.sync()
	id, _ := w.store.Add(Values{Name: "Review", Start: "2026-12-09T14:00:00-07:00"}, "", "", "")
	w.sync()
	// The run ended before the Google ID was kept.
	w.store.rows[id].GoogleID, w.store.rows[id].SyncCheck = "", ""
	w.cal.SyncToken = "s0"
	w.sync()
	w.sync()
	if len(w.google.live()) != 1 {
		t.Errorf("Google has %d events, want 1", len(w.google.live()))
	}
	if w.store.rows[id].GoogleID == "" {
		t.Error("the row was not linked again")
	}
}

func TestDuplicatedRowBecomesItsOwnEvent(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Planning", "2026-12-09T10:00:00-07:00", "2026-12-09T11:00:00-07:00"))
	w.sync()
	original := w.store.byName("Planning")
	cancelled := w.store.duplicate(original.ID)
	w.store.edit(cancelled, func(v *Values) { v.Status = statusCancelled })
	renamed := w.store.duplicate(original.ID)
	w.store.edit(renamed, func(v *Values) { v.Name = "Planning (copy)" })
	w.sync()
	w.sync()
	names := map[string]int{}
	for _, event := range w.google.live() {
		names[event.Summary]++
	}
	if names["Planning"] != 1 || names["Planning (copy)"] != 1 || len(names) != 2 {
		t.Errorf("Google has %v, want the original and the renamed copy", names)
	}
	if row := w.store.rows[original.ID]; row == nil || row.Values.Name != "Planning" {
		t.Errorf("the original row is %+v", row)
	}
	if w.store.rows[renamed].GoogleID == original.GoogleID {
		t.Error("the copy still points at the original event")
	}
}

func TestEditOfEventDeletedInGoogleMakesNewEvent(t *testing.T) {
	w := newWorld(t)
	w.google.put(timed("Sync", "2026-12-08T09:00:00-07:00", "2026-12-08T09:30:00-07:00"))
	w.sync()
	row := w.store.byName("Sync")
	delete(w.google.events, row.GoogleID) // gone without a trace
	w.store.edit(row.ID, func(v *Values) { v.Name = "Sync (kept)" })
	w.sync()
	if live := w.google.live(); len(live) != 1 || live[0].Summary != "Sync (kept)" {
		t.Errorf("Google has %+v", live)
	}
}

func TestFingerprintIgnoresOffsets(t *testing.T) {
	a := Values{Name: "X", Start: "2026-12-08T09:00:00-07:00", End: "2026-12-08T10:00:00-07:00", Status: "Confirmed"}
	b := Values{Name: "X", Start: "2026-12-08T16:00:00Z", End: "2026-12-08T17:00:00Z", Status: "Confirmed"}
	if fingerprint(a) != fingerprint(b) {
		t.Error("the same moments hash apart")
	}
	c := b
	c.Location = "Room 2"
	if fingerprint(b) == fingerprint(c) {
		t.Error("a new location hashes the same")
	}
}

func TestGoogleAnswersMapForThePerson(t *testing.T) {
	saved := relay
	defer func() { relay = saved }()
	login := "google"
	answer := func(status int, body string) {
		relay = func(request leafen.RelayRequest) (leafen.RelayResponse, error) {
			if request.Headers["Authorization"] != "Bearer {{oauth:"+login+"}}" {
				t.Errorf("no Google sign-in header: %v", request.Headers)
			}
			return leafen.RelayResponse{Status: status, Body: body}, nil
		}
	}
	answer(410, "")
	if _, err := (relayGoogle{login: "google"}).List("primary", "s1", ""); !errors.Is(err, errSyncExpired) {
		t.Errorf("410 with a sync token: %v", err)
	}
	if err := (relayGoogle{login: "google"}).Delete("primary", "e1"); !errors.Is(err, errGone) {
		t.Errorf("410 on delete: %v", err)
	}
	answer(401, "")
	if _, err := (relayGoogle{login: "google"}).List("primary", "", ""); !errors.Is(err, errLogin) {
		t.Errorf("401: %v", err)
	}
	answer(400, `{"error":{"message":"Bad start time"}}`)
	if _, err := (relayGoogle{login: "google"}).Insert("primary", map[string]any{}); err == nil || !strings.Contains(err.Error(), "Bad start time") {
		t.Errorf("400: %v", err)
	}
	answer(200, `{"items":[{"id":"a","summary":"A"}],"nextSyncToken":"tok"}`)
	page, err := (relayGoogle{login: "google"}).List("me@example.com", "", "")
	if err != nil || len(page.Items) != 1 || page.NextSyncToken != "tok" {
		t.Errorf("list: %+v %v", page, err)
	}
	// Each login slot signs in with its own Google account.
	login = "google3"
	if _, err := (relayGoogle{login: "google3"}).List("work@example.com", "", ""); err != nil {
		t.Errorf("second login: %v", err)
	}
}

func TestRefusedRowIsSkippedNotBlocking(t *testing.T) {
	w := newWorld(t)
	w.sync()
	w.store.Add(Values{Name: "Bad row", Start: "2026-12-09T14:00:00-07:00", End: "2026-12-09T13:00:00-07:00"}, "", "", "")
	w.store.Add(Values{Name: "Good row", Start: "2026-12-09T15:00:00-07:00"}, "", "", "")
	stats := w.sync()
	if stats.ToGoogle != 1 || len(stats.Problems) != 1 || !strings.Contains(stats.Problems[0], "Bad row") {
		t.Fatalf("stats %+v", stats)
	}
	if w.store.byName("Good row").GoogleID == "" {
		t.Error("the good row did not sync")
	}
}

// ---- Google Meet ----

func TestMeetAskedFromLeafenGetsItsLink(t *testing.T) {
	w := newWorld(t)
	id, _ := w.store.Add(Values{Name: "Client call", Start: "2026-12-09T10:00:00-07:00", End: "2026-12-09T11:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	row := w.store.rows[id]
	if row.GoogleID == "" {
		t.Fatal("the row did not reach Google")
	}
	if len(w.google.meetAsks) != 1 || w.google.meetAsks[0] != "leafen-meet-"+id+"-c1" {
		t.Fatalf("Meet requests %v, want one for the row", w.google.meetAsks)
	}
	// Google is still making the Meet: the box stays ticked, no link yet.
	w.sync()
	if !row.Values.Meet || row.Values.MeetLink != "" {
		t.Fatalf("while pending the row has Meet %v, link %q", row.Values.Meet, row.Values.MeetLink)
	}
	w.google.finishMeets()
	w.sync()
	want := "https://meet.google.com/" + row.GoogleID
	if row.Values.MeetLink != want || !row.Values.Meet {
		t.Fatalf("Meet link is %q, want %q", row.Values.MeetLink, want)
	}
	if len(w.google.meetAsks) != 1 {
		t.Errorf("asked for %d Meets, want 1", len(w.google.meetAsks))
	}
	// Settled: nothing more goes either way.
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 {
		t.Errorf("a settled Meet keeps syncing: %+v", stats)
	}
}

func TestMeetLinkMadeAtOnceComesBack(t *testing.T) {
	w := newWorld(t)
	w.google.meetNow = true
	id, _ := w.store.Add(Values{Name: "Interview", Start: "2026-12-09T13:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	w.sync()
	row := w.store.rows[id]
	if row.Values.MeetLink != "https://meet.google.com/"+row.GoogleID {
		t.Fatalf("Meet link is %q", row.Values.MeetLink)
	}
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 {
		t.Errorf("a settled Meet keeps syncing: %+v", stats)
	}
}

func TestMeetFromGoogleFillsTheRow(t *testing.T) {
	w := newWorld(t)
	event := timed("Planning", "2026-12-10T09:00:00-07:00", "2026-12-10T10:00:00-07:00")
	event.Conference = &Conference{}
	event.Conference.Solution.Key.Type = meetType
	event.Conference.EntryPoints = append(event.Conference.EntryPoints, struct {
		Type string `json:"entryPointType"`
		URI  string `json:"uri"`
	}{"video", "https://meet.google.com/abc-defg-hij"})
	w.google.put(event)
	w.google.put(timed("No meeting", "2026-12-10T11:00:00-07:00", "2026-12-10T12:00:00-07:00"))
	w.sync()
	planning := w.store.byName("Planning").Values
	if !planning.Meet || planning.MeetLink != "https://meet.google.com/abc-defg-hij" {
		t.Errorf("Planning has Meet %v, link %q", planning.Meet, planning.MeetLink)
	}
	if plain := w.store.byName("No meeting").Values; plain.Meet || plain.MeetLink != "" {
		t.Errorf("an event without a Meet got Meet %v, link %q", plain.Meet, plain.MeetLink)
	}
	if len(w.google.meetAsks) != 0 {
		t.Errorf("asked Google for Meets %v", w.google.meetAsks)
	}
}

func TestEditingAMeetingKeepsItsMeet(t *testing.T) {
	w := newWorld(t)
	w.google.meetNow = true
	id, _ := w.store.Add(Values{Name: "Review", Start: "2026-12-11T10:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	w.sync()
	row := w.store.rows[id]
	link := row.Values.MeetLink
	w.store.edit(id, func(v *Values) { v.Name = "Design review" })
	w.sync()
	w.sync()
	if len(w.google.meetAsks) != 1 {
		t.Errorf("asked for %d Meets, want 1", len(w.google.meetAsks))
	}
	event := w.google.events[row.GoogleID].event
	if event.Summary != "Design review" || event.HangoutLink != link || row.Values.MeetLink != link {
		t.Errorf("after the edit Google has %q with %q, the row has %q, want %q", event.Summary, event.HangoutLink, row.Values.MeetLink, link)
	}
}

func TestUntickingMeetKeepsTheMeeting(t *testing.T) {
	w := newWorld(t)
	w.google.meetNow = true
	id, _ := w.store.Add(Values{Name: "Sync-up", Start: "2026-12-12T10:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	w.sync()
	row := w.store.rows[id]
	link := row.Values.MeetLink
	w.store.edit(id, func(v *Values) { v.Meet = false })
	w.sync()
	w.sync()
	if event := w.google.events[row.GoogleID].event; event.HangoutLink != link {
		t.Errorf("unticking removed the Meet in Google: %q", event.HangoutLink)
	}
	if !row.Values.Meet || row.Values.MeetLink != link {
		t.Errorf("the row shows Meet %v, link %q, want it back as in Google", row.Values.Meet, row.Values.MeetLink)
	}
}

func TestRowsWithoutMeetKeepTheirSyncCheck(t *testing.T) {
	values := Values{Name: "Standup", Start: "2026-12-08T09:00:00-07:00", Location: "Room 2", Notes: "Agenda", Status: statusConfirmed}
	// The fingerprint as version 0.1.1 wrote it, before Meet support.
	parts := []string{"Standup", moment(values.Start), moment(values.Start), "Room 2", "Agenda", "confirmed"}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	if fingerprint(values) != hex.EncodeToString(sum[:8]) {
		t.Error("a row without a Meet hashes differently than before, so every row would be pushed again")
	}
	ticked := values
	ticked.Meet = true
	if fingerprint(ticked) == fingerprint(values) {
		t.Error("ticking Add Google Meet hashes the same")
	}
	linked := ticked
	linked.MeetLink = "https://meet.google.com/abc"
	if fingerprint(linked) == fingerprint(ticked) {
		t.Error("a new Meet link hashes the same")
	}
}

// A database made before 0.2.0 has no Meet columns: a Meet in Google must
// not make the row bounce between Leafen and Google on every run.
func TestMeetWithoutMeetColumnsSettles(t *testing.T) {
	w := newWorld(t)
	w.noMeet, w.store.noMeet = true, true
	w.google.meetNow = true
	event := timed("Planning", "2026-12-10T09:00:00-07:00", "2026-12-10T10:00:00-07:00")
	event.HangoutLink = "https://meet.google.com/abc-defg-hij"
	w.google.put(event)
	w.sync()
	row := w.store.byName("Planning")
	if row == nil || row.Values.Meet || row.Values.MeetLink != "" {
		t.Fatalf("the row is %+v, want it without Meet values", row)
	}
	w.store.edit(row.ID, func(v *Values) { v.Location = "Room 2" })
	w.sync()
	w.google.calls = nil
	for range 3 {
		if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 {
			t.Fatalf("the row keeps syncing: %+v", stats)
		}
	}
	if got := w.google.events[row.GoogleID].event; got.HangoutLink == "" || got.Location != "Room 2" {
		t.Errorf("Google has %q at %q, want the Meet kept and the edit sent", got.HangoutLink, got.Location)
	}
	if len(w.google.meetAsks) != 0 {
		t.Errorf("asked Google for Meets %v", w.google.meetAsks)
	}
}

// Meet columns added by hand: names close to the app's are found, and a
// half-set-up calendar says what to fix instead of failing quietly.
func TestFindMeetColumns(t *testing.T) {
	col := func(name, kind string) leafen.Column { return leafen.Column{Name: name, Type: kind} }
	base := []leafen.Column{col("Name", "title"), col("Google link", "url"), col("Notes", "rich_text")}
	cases := []struct {
		name          string
		extra         []leafen.Column
		meet, link    string
		problemNeeded bool
	}{
		{"exact names", []leafen.Column{col("Add Google Meet", "checkbox"), col("Meet link", "url")}, "Add Google Meet", "Meet link", false},
		{"other capitals and spaces", []leafen.Column{col("add google  Meet ", "checkbox"), col("Meet Link", "url")}, "add google  Meet ", "Meet Link", false},
		{"close names", []leafen.Column{col("Add Meet Link", "checkbox"), col("Google Meet link", "rich_text")}, "Add Meet Link", "Google Meet link", false},
		{"no Meet columns", nil, "", "", false},
		{"link column missing", []leafen.Column{col("Add Google Meet", "checkbox")}, "", "", true},
		{"link column named wrong", []leafen.Column{col("Add Google Meet", "checkbox"), col("Video", "url")}, "", "", true},
		{"checkbox missing", []leafen.Column{col("Meet link", "url")}, "", "", true},
		{"checkbox of the wrong type", []leafen.Column{col("Add Google Meet", "rich_text"), col("Meet link", "url")}, "", "", true},
		{"link of the wrong type", []leafen.Column{col("Add Google Meet", "checkbox"), col("Meet link", "checkbox")}, "", "", true},
	}
	for _, c := range cases {
		meet, link, problem := findMeetColumns(append(append([]leafen.Column{}, base...), c.extra...))
		if meet != c.meet || link != c.link || (problem != "") != c.problemNeeded {
			t.Errorf("%s: got %q, %q, problem %q", c.name, meet, link, problem)
		}
	}
}

// Google made the Meet at once: its answer to the insert carries the link,
// and the row gets it in the same run.
func TestMeetLinkFromGooglesAnswer(t *testing.T) {
	w := newWorld(t)
	w.google.meetNow = true
	id, _ := w.store.Add(Values{Name: "Interview", Start: "2026-12-09T13:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	row := w.store.rows[id]
	if row.Values.MeetLink != "https://meet.google.com/"+row.GoogleID {
		t.Fatalf("after one run the Meet link is %q", row.Values.MeetLink)
	}
	w.sync() // the insert's echo fills in Status
	w.google.calls = nil
	if stats := w.sync(); stats.FromGoogle+stats.ToGoogle != 0 || strings.Join(w.google.calls, ",") != "list" {
		t.Errorf("a settled Meet keeps syncing: %+v, calls %v", stats, w.google.calls)
	}
}

// Google finished the Meet without listing the event as changed: the
// sync looks the event up itself.
func TestMeetLinkFetchedWhenNotListed(t *testing.T) {
	w := newWorld(t)
	id, _ := w.store.Add(Values{Name: "Client call", Start: "2026-12-09T10:00:00-07:00", Meet: true}, "", "", "")
	w.sync()
	w.sync() // the list echoes the insert: still pending
	row := w.store.rows[id]
	if row.Values.MeetLink != "" {
		t.Fatalf("the link came while pending: %q", row.Values.MeetLink)
	}
	// Finish the Meet quietly, as if Google never lists it again.
	found := w.google.events[row.GoogleID]
	found.event.Conference = nil
	found.event.HangoutLink = "https://meet.google.com/quiet"
	w.sync()
	if row.Values.MeetLink != "https://meet.google.com/quiet" {
		t.Fatalf("the Meet link is %q, want it looked up", row.Values.MeetLink)
	}
	w.google.calls = nil
	w.sync()
	if strings.Contains(strings.Join(w.google.calls, ","), "get") {
		t.Errorf("a row with its link is still looked up: %v", w.google.calls)
	}
}
