package main

// The two-way sync, for one or more Google calendars. Each run:
//
//  1. Pull: each calendar's changes since the last sync come into the database.
//  2. Meet links Google made after the push that asked for them are looked up.
//  3. Push: rows changed in Leafen since the last sync go to their calendar.
//
// A row's "Sync check" is the fingerprint of its values at the last sync.
// A row whose values no longer match it was changed in Leafen. When both
// sides changed, the newer change wins.
//
// Calendars: a row's "Account" names the calendar it belongs in; a row
// without one goes to the first calendar. Its "Google ID" says where its
// event is now: "key:eventID", or just the event ID for the plain calendar
// (all rows before 0.3.0). An Account that differs from where the event is
// moves the event: made in the new calendar, deleted in the old one.
//
// Deleting: an event deleted in Google goes to the Leafen trash. A row set
// to Cancelled deletes its event in Google. A row put in the trash by hand
// leaves Google alone, so a slip in Leafen never deletes a real meeting.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Google is one Google login's calendars, reached through Leafen's relay.
type Google interface {
	List(calendarID, syncToken, pageToken string) (Page, error)
	Insert(calendarID string, body map[string]any) (Event, error)
	Patch(calendarID, eventID string, body map[string]any) (Event, error)
	Get(calendarID, eventID string) (Event, error)
	// Instances lists a series' meetings between two moments (RFC 3339).
	Instances(calendarID, seriesID, timeMin, timeMax, pageToken string) (Page, error)
	// Range lists the events between two moments, each meeting of a
	// repeating series on its own.
	Range(calendarID, timeMin, timeMax, pageToken string) (Page, error)
	Delete(calendarID, eventID string) error
}

// Page is one page of Google's event list.
type Page struct {
	Items         []Event
	NextPageToken string
	NextSyncToken string
}

// Store is the person's calendar database.
type Store interface {
	All() ([]Row, error)
	Add(values Values, googleID, link, check string) (string, error)
	Update(rowID string, values *Values, googleID, link, check string) error
	Trash(rowID string) error
	Flush() error
}

var (
	// errSyncExpired is Google's 410: the sync token is too old.
	errSyncExpired = errors.New("google: the sync token expired")
	// errGone is Google's 404 or 410 for one event.
	errGone = errors.New("google: the event is gone")
	// errLogin says the person must sign in to Google again.
	errLogin = errors.New("google: sign in to Google again")
	// errRejected is Google refusing one event's values (a 400): the sync
	// skips that row and goes on.
	errRejected = errors.New("Google did not accept this event")
)

// storeError is the database failing. It stops the run; a Google failure
// stops only its calendar.
type storeError struct{ err error }

func (failure storeError) Error() string { return failure.err.Error() }
func (failure storeError) Unwrap() error { return failure.err }

func stored(err error) error {
	if err == nil {
		return nil
	}
	return storeError{err}
}

// CalendarState is what the sync keeps for one calendar between runs.
type CalendarState struct {
	CalendarID string `json:"calendarId"`
	TimeZone   string `json:"timeZone,omitempty"`
	SyncToken  string `json:"syncToken,omitempty"`
	PageToken  string `json:"pageToken,omitempty"`
	// Initial is true until the first full pull is done.
	Initial   bool   `json:"initial"`
	Cutoff    string `json:"cutoff,omitempty"`
	LastError string `json:"lastError,omitempty"`

	// Repeating series: each meeting is a row, from 30 days back to
	// WindowEnd (90 days ahead, moved on once a day). Series are the ones
	// whose meetings are still to be made or brought up to date.
	WindowEnd   string      `json:"windowEnd,omitempty"`
	RefillTo    string      `json:"refillTo,omitempty"`
	RefillToken string      `json:"refillToken,omitempty"`
	Series      []SeriesJob `json:"series,omitempty"`
	// SeriesReady is true once the rows of series from before 0.4.0 (one
	// row a series) were queued to become rows a meeting.
	SeriesReady bool `json:"seriesReady,omitempty"`
}

// Stats counts what one run did.
type Stats struct {
	FromGoogle int  `json:"fromGoogle"`
	ToGoogle   int  `json:"toGoogle"`
	Deleted    int  `json:"deleted"`
	Trashed    int  `json:"trashed"`
	More       bool `json:"more"`
	// Problems names rows Google refused, so the person can fix them.
	Problems []string `json:"problems,omitempty"`
	// Notices are told to the person once (a move refused).
	Notices []string `json:"notices,omitempty"`
}

func (stats *Stats) problem(name, text string) {
	if len(stats.Problems) >= 5 {
		return
	}
	if name == "" {
		name = "(no name)"
	}
	stats.Problems = append(stats.Problems, fmt.Sprintf("%q: %s", name, text))
}

// CalendarSync is one calendar a run syncs.
type CalendarSync struct {
	// Key names the calendar in rows ("Account" and "Google ID").
	Key    string
	Google Google
	State  *CalendarState
	// Failed is what stopped this calendar in this run (its sign-in, or
	// Google failing); the other calendars go on.
	Failed error
}

// Engine runs one sync. Budget is how many outside calls it may make,
// since a Leafen worker run has a fixed number of host calls.
type Engine struct {
	// Calendars are synced in order; the first is where rows without an
	// Account go.
	Calendars []*CalendarSync
	// PlainKey is the calendar whose Google IDs are kept without a key.
	PlainKey string
	Store    Store
	Now      time.Time
	Budget   int
	// NoMeet says the database lacks the Meet columns (made before 0.2.0
	// and not added by hand): the sync then leaves Meets out entirely, so
	// a Meet it can't store never looks like a change.
	NoMeet bool
	// NoAccount says the database has no Account column: rows then can't
	// name a calendar, so they all stay with the one their event is in.
	NoAccount bool

	calls    int
	byKey    map[string]*CalendarSync
	byGoogle map[string]*Row
	byID     map[string]*Row
	// Rows the pull or a Meet lookup decided this run, so the push leaves them.
	decided map[string]bool
	tagged  int
	// seriesRows are the meeting rows of each series, by calendar and
	// series; oldSeries the one-row-a-series rows waiting to be replaced.
	seriesRows map[string][]*Row
	oldSeries  map[string]bool
}

// maxTagsPerRun bounds how many rows one run gives an Account they lack
// (rows from before 0.3.0), so a big calendar's tags don't crowd out the sync.
const maxTagsPerRun = 300

func (engine *Engine) spend() bool {
	if engine.calls >= engine.Budget {
		return false
	}
	engine.calls++
	return true
}

func googleKey(calendar, eventID string) string { return calendar + "\x00" + eventID }

// googleID is how a row keeps where its event is.
func (engine *Engine) googleID(calendar, eventID string) string {
	if calendar == engine.PlainKey {
		return eventID
	}
	return calendar + ":" + eventID
}

// linked is the calendar and event a row's Google ID names.
func (engine *Engine) linked(row *Row) (string, string) {
	if index := strings.IndexByte(row.GoogleID, ':'); index > 0 {
		return row.GoogleID[:index], row.GoogleID[index+1:]
	}
	return engine.PlainKey, row.GoogleID
}

// target is the calendar a row belongs in.
func (engine *Engine) target(row *Row) string {
	if row.Values.Account != "" && !engine.NoAccount {
		return row.Values.Account
	}
	if row.GoogleID != "" {
		key, _ := engine.linked(row)
		return key
	}
	return engine.Calendars[0].Key
}

// Run syncs once and updates each calendar's state. It returns the run's
// stats; on an error, the stats say what was done before it. A calendar
// that failed has Failed set, and the run goes on without it.
func (engine *Engine) Run() (Stats, error) {
	stats := Stats{}
	if len(engine.Calendars) == 0 {
		return stats, nil
	}
	engine.byKey = map[string]*CalendarSync{}
	for _, calendar := range engine.Calendars {
		engine.byKey[calendar.Key] = calendar
		state := calendar.State
		if state.CalendarID == "" {
			state.CalendarID = "primary"
		}
		if state.SyncToken == "" && state.PageToken == "" {
			state.Initial = true
		}
		if state.Initial && state.Cutoff == "" {
			state.Cutoff = engine.Now.AddDate(0, 0, -30).Format(dayLayout)
		}
		if state.WindowEnd == "" {
			state.WindowEnd = engine.windowEnd()
		}
	}
	if engine.PlainKey == "" {
		engine.PlainKey = engine.Calendars[0].Key
	}
	rows, err := engine.Store.All()
	if err != nil {
		return stats, err
	}
	engine.byGoogle, engine.byID, engine.decided = map[string]*Row{}, map[string]*Row{}, map[string]bool{}
	engine.seriesRows, engine.oldSeries = map[string][]*Row{}, map[string]bool{}
	// Oldest rows first, so a row duplicated in Leafen (which copies its
	// Google ID) loses the event to the row it was copied from.
	byAge := make([]*Row, len(rows))
	for index := range rows {
		byAge[index] = &rows[index]
	}
	sort.SliceStable(byAge, func(a, b int) bool { return byAge[a].CreatedAt < byAge[b].CreatedAt })
	for _, row := range byAge {
		engine.byID[row.ID] = row
		if row.GoogleID == "" {
			continue
		}
		key, id := engine.linked(row)
		if engine.byGoogle[googleKey(key, id)] != nil {
			if err := engine.detach(row); err != nil {
				return stats, err
			}
			continue
		}
		engine.byGoogle[googleKey(key, id)] = row
		engine.indexSeries(key, id, row)
	}
	for _, calendar := range engine.Calendars {
		engine.queueOldSeries(calendar, rows)
	}
	finish := func(err error) (Stats, error) {
		if flushErr := engine.Store.Flush(); err == nil {
			err = flushErr
		}
		return stats, err
	}
	for _, calendar := range engine.Calendars {
		if err := engine.pull(calendar, &stats); err != nil {
			if errors.As(err, &storeError{}) {
				return finish(err)
			}
			calendar.Failed = err
		}
	}
	// Each repeating series' meetings, then the days the window reached.
	for _, calendar := range engine.Calendars {
		if calendar.Failed != nil {
			continue
		}
		err := engine.expandSeries(calendar, &stats)
		if err == nil {
			err = engine.refill(calendar, &stats)
		}
		if err != nil {
			if errors.As(err, &storeError{}) {
				return finish(err)
			}
			calendar.Failed = err
		}
	}
	if err := engine.fetchMeetLinks(&stats, rows); err != nil {
		return finish(err)
	}
	return finish(engine.push(&stats, rows))
}

// detach unlinks a copy of another row from that row's event, so the push
// makes it a new event of its own (with its own Meet) and never changes or
// deletes the original's.
func (engine *Engine) detach(row *Row) error {
	row.Values.MeetLink = ""
	row.GoogleID, row.GoogleLink, row.SyncCheck = "", "", ""
	return stored(engine.Store.Update(row.ID, &row.Values, "", "", ""))
}

func (engine *Engine) pull(calendar *CalendarSync, stats *Stats) error {
	state := calendar.State
	cutoff, _ := time.Parse(dayLayout, state.Cutoff)
	for {
		if !engine.spend() {
			stats.More = true
			return nil
		}
		page, err := calendar.Google.List(state.CalendarID, state.SyncToken, state.PageToken)
		if errors.Is(err, errSyncExpired) {
			// Start over: rows match their events by Google ID, so nothing doubles.
			state.SyncToken, state.PageToken, state.Initial, state.Cutoff = "", "", true, engine.Now.AddDate(0, 0, -30).Format(dayLayout)
			cutoff, _ = time.Parse(dayLayout, state.Cutoff)
			continue
		}
		if err != nil {
			return err
		}
		for _, event := range page.Items {
			if engine.calls >= engine.Budget {
				// Out of calls mid-page: keep the tokens, so the next run reads
				// this page again. Rows already made match by Google ID.
				stats.More = true
				return nil
			}
			if err := engine.pullEvent(calendar, event, cutoff, stats); err != nil {
				return err
			}
		}
		if page.NextPageToken != "" {
			state.PageToken = page.NextPageToken
			continue
		}
		state.PageToken = ""
		if page.NextSyncToken != "" {
			state.SyncToken = page.NextSyncToken
		}
		state.Initial = false
		return nil
	}
}

func (engine *Engine) pullEvent(calendar *CalendarSync, event Event, cutoff time.Time, stats *Stats) error {
	if skipped(event) {
		return nil
	}
	key := googleKey(calendar.Key, event.ID)
	row := engine.byGoogle[key]
	if event.Status == "cancelled" {
		// A deleted event, a deleted series (all its meetings), or one
		// deleted meeting of a series.
		if err := engine.dropSeries(calendar, event.ID, stats); err != nil {
			return err
		}
		return engine.trash(calendar, engine.byGoogle[key], stats)
	}
	if len(event.Recurrence) > 0 {
		// A repeating series: its meetings become rows (expandSeries).
		if !(calendar.State.Initial && endsBefore(event, cutoff)) {
			engine.queueSeries(calendar, event.ID)
		}
		return nil
	}
	if event.RecurringEventID != "" && row == nil && !engine.inWindow(event) {
		return nil // one changed meeting outside the window
	}
	if calendar.State.Initial && endsBefore(event, cutoff) {
		return nil
	}
	return engine.upsert(calendar, event, row, stats)
}

// trash moves a row to the trash because its event is gone from Google.
func (engine *Engine) trash(calendar *CalendarSync, row *Row, stats *Stats) error {
	if row == nil {
		return nil
	}
	engine.calls++
	if err := engine.Store.Trash(row.ID); err != nil {
		return stored(err)
	}
	if row.GoogleID != "" {
		key, id := engine.linked(row)
		delete(engine.byGoogle, googleKey(key, id))
	}
	delete(engine.byID, row.ID)
	stats.Trashed++
	return nil
}

// upsert makes or updates the row of an event (or of one meeting).
func (engine *Engine) upsert(calendar *CalendarSync, event Event, row *Row, stats *Stats) error {
	key := googleKey(calendar.Key, event.ID)
	values := fromEvent(event)
	if engine.NoMeet {
		values.Meet, values.MeetLink = false, ""
	}
	check := fingerprint(values)
	if row == nil {
		// An event this app made whose row lost its Google ID: link them again.
		if linked := engine.byID[event.Extended.Private["leafenRow"]]; linked != nil && linked.GoogleID == "" {
			row = linked
		}
	}
	googleID := engine.googleID(calendar.Key, event.ID)
	if row == nil {
		values.Account = calendar.Key
		engine.calls++
		id, err := engine.Store.Add(values, googleID, event.HTMLLink, check)
		if err != nil {
			return stored(err)
		}
		added := &Row{ID: id, Values: values, GoogleID: googleID, GoogleLink: event.HTMLLink, SyncCheck: check}
		engine.byGoogle[key], engine.byID[id] = added, added
		engine.indexSeries(calendar.Key, event.ID, added)
		engine.decided[id] = true
		stats.FromGoogle++
		return nil
	}
	// The row keeps the calendar it names: a move it waits for still goes.
	values.Account = row.Values.Account
	if values.Account == "" && !engine.NoAccount {
		values.Account = calendar.Key
	}
	changedHere := row.GoogleID != "" && fingerprint(row.Values) != row.SyncCheck
	if changedHere && !newer(event.Updated, row.UpdatedAt) {
		return nil // Leafen's change is newer: the push sends it.
	}
	if !changedHere && check == row.SyncCheck && row.GoogleID == googleID && values.Account == row.Values.Account {
		return nil // nothing new (often the echo of this app's own change)
	}
	if err := engine.Store.Update(row.ID, &values, googleID, event.HTMLLink, check); err != nil {
		return stored(err)
	}
	row.Values, row.GoogleID, row.GoogleLink, row.SyncCheck = values, googleID, event.HTMLLink, check
	engine.byGoogle[key] = row
	engine.decided[row.ID] = true
	stats.FromGoogle++
	return nil
}

// meetLinkFetches caps how many waiting Meet links one run looks up.
const meetLinkFetches = 10

// fetchMeetLinks looks up, one by one, events whose row asked for a Meet
// and has no link yet. Google doesn't always list an event again when it
// finishes making its Meet, so waiting for the list could wait forever.
func (engine *Engine) fetchMeetLinks(stats *Stats, rows []Row) error {
	if engine.NoMeet {
		return nil
	}
	fetched := 0
	for index := range rows {
		row := engine.byID[rows[index].ID]
		if row == nil || engine.decided[row.ID] || row.GoogleID == "" || !row.Values.Meet || row.Values.MeetLink != "" {
			continue
		}
		if fingerprint(row.Values) != row.SyncCheck {
			continue // changed in Leafen: the push sends it, and the link comes after
		}
		key, eventID := engine.linked(row)
		calendar := engine.byKey[key]
		if calendar == nil || calendar.Failed != nil || engine.target(row) != key {
			continue
		}
		if fetched == meetLinkFetches || !engine.spend() {
			stats.More = true
			return nil
		}
		fetched++
		event, err := calendar.Google.Get(calendar.State.CalendarID, eventID)
		if errors.Is(err, errGone) || errors.Is(err, errRejected) {
			continue // the next list says what happened to it
		}
		if err != nil {
			calendar.Failed = err
			continue
		}
		if _, link := meet(event); link != "" {
			if err := engine.saveMeetLink(row, link, key, event); err != nil {
				return err
			}
			engine.decided[row.ID] = true
			stats.FromGoogle++
		}
	}
	return nil
}

// saveMeetLink keeps the Meet link Google made for a row's event, with the
// row's other values as they are.
func (engine *Engine) saveMeetLink(row *Row, link, calendar string, event Event) error {
	values := row.Values
	values.MeetLink = link
	return engine.sentValues(row, values, calendar, event)
}

// sentValues keeps new values for a row, and where its event now is.
func (engine *Engine) sentValues(row *Row, values Values, calendar string, event Event) error {
	if !engine.NoAccount {
		values.Account = calendar
	}
	check := fingerprint(values)
	googleID := engine.googleID(calendar, event.ID)
	if err := engine.Store.Update(row.ID, &values, googleID, event.HTMLLink, check); err != nil {
		return stored(err)
	}
	row.Values, row.GoogleID, row.SyncCheck = values, googleID, check
	return nil
}

// sent keeps what Google answered to a row the push sent: its event, the
// calendar it is in, and the Meet link when Google made it at once.
func (engine *Engine) sent(row *Row, values Values, calendar string, event Event) error {
	if values.Meet && values.MeetLink == "" && !engine.NoMeet {
		if _, link := meet(event); link != "" {
			values.MeetLink = link
			return engine.sentValues(row, values, calendar, event)
		}
	}
	if (values.Account != calendar && !engine.NoAccount) || values.MeetLink != row.Values.MeetLink {
		return engine.sentValues(row, values, calendar, event)
	}
	googleID := engine.googleID(calendar, event.ID)
	if err := engine.Store.Update(row.ID, nil, googleID, event.HTMLLink, fingerprint(values)); err != nil {
		return stored(err)
	}
	row.GoogleID = googleID
	return nil
}

// keepGuestsMeeting refuses to move an event that has other guests: a
// move makes a new event without them and deletes theirs. The row's
// Account goes back to where the event is, and the person is told.
func (engine *Engine) keepGuestsMeeting(row *Row, linkedKey, eventID string, stats *Stats) (bool, error) {
	from := engine.byKey[linkedKey]
	if from == nil {
		return false, nil // its calendar isn't synced: the old event stays as it is
	}
	if !engine.spend() {
		stats.More = true
		return true, nil
	}
	event, err := from.Google.Get(from.State.CalendarID, eventID)
	if errors.Is(err, errGone) {
		return false, nil
	}
	if err != nil {
		from.Failed = err
		return true, nil
	}
	if !hasGuests(event) {
		return false, nil
	}
	values := row.Values
	values.Account = linkedKey
	if err := engine.Store.Update(row.ID, &values, row.GoogleID, "", row.SyncCheck); err != nil {
		return true, stored(err)
	}
	row.Values = values
	name := values.Name
	if name == "" {
		name = "(no name)"
	}
	stats.Notices = append(stats.Notices, fmt.Sprintf("%q has guests, so it stayed in its calendar. Moving it would cancel it for them. Move it in Google Calendar.", name))
	return true, nil
}

func (engine *Engine) push(stats *Stats, rows []Row) error {
	// fail stops a calendar for the rest of the run, unless Google only
	// refused this row (reported) — then the push goes on.
	fail := func(calendar *CalendarSync, row *Row, err error) bool {
		if errors.Is(err, errRejected) {
			stats.problem(row.Values.Name, err.Error())
			return false
		}
		calendar.Failed = err
		return true
	}
	// Oldest changes first, so a long backlog goes out in order.
	ordered := make([]*Row, 0, len(rows))
	for index := range rows {
		if row := engine.byID[rows[index].ID]; row != nil && !engine.decided[row.ID] {
			ordered = append(ordered, row)
		}
	}
	sort.SliceStable(ordered, func(a, b int) bool { return ordered[a].UpdatedAt < ordered[b].UpdatedAt })

	for _, row := range ordered {
		values := row.Values
		if values.Start == "" {
			continue // no date yet: nothing Google can hold
		}
		if engine.oldSeries[row.ID] {
			continue // a whole series as one row: its meetings replace it
		}
		if row.AccountUnknown != "" && !engine.NoAccount {
			stats.problem(values.Name, fmt.Sprintf("its Account %q is not one of your calendars on the app's page", row.AccountUnknown))
			continue
		}
		key := engine.target(row)
		calendar := engine.byKey[key]
		if calendar == nil {
			continue // a calendar no longer synced: its rows stay as they are
		}
		if calendar.Failed != nil {
			continue
		}
		linkedKey, eventID := engine.linked(row)
		moving := row.GoogleID != "" && linkedKey != key
		check := fingerprint(values)
		if row.GoogleID != "" && !moving && check == row.SyncCheck {
			if values.Account == "" && !engine.NoAccount && engine.tagged < maxTagsPerRun {
				// A row from before 0.3.0: name its calendar.
				engine.tagged++
				values.Account = key
				if err := engine.Store.Update(row.ID, &values, row.GoogleID, "", row.SyncCheck); err != nil {
					return stored(err)
				}
				row.Values = values
			}
			continue
		}
		if !engine.spend() {
			stats.More = true
			return nil
		}
		zone := calendar.State.TimeZone
		switch {
		case row.GoogleID == "" && values.Status == statusCancelled:
			// Never in Google and cancelled: nothing to send.
			engine.calls--
		case values.Status == statusCancelled:
			// Cancelled: delete it where it is.
			if from := engine.byKey[linkedKey]; from != nil && from.Failed == nil {
				if err := from.Google.Delete(from.State.CalendarID, eventID); err != nil && !errors.Is(err, errGone) {
					fail(from, row, err)
					continue
				}
			} else if moving {
				continue // its calendar isn't synced or failed: leave it
			}
			engine.calls++
			if err := engine.Store.Trash(row.ID); err != nil {
				return stored(err)
			}
			stats.Deleted++
		case row.GoogleID == "" || moving:
			if moving {
				kept, err := engine.keepGuestsMeeting(row, linkedKey, eventID, stats)
				if err != nil {
					return err
				}
				if kept {
					continue
				}
			}
			body := values
			if moving {
				body.MeetLink = "" // a new event gets its own Meet
			}
			event, err := calendar.Google.Insert(calendar.State.CalendarID, toEvent(row.ID, key, body, zone))
			if err != nil {
				fail(calendar, row, err)
				continue
			}
			if err := engine.sent(row, body, key, event); err != nil {
				return err
			}
			if moving {
				// The event is in its new calendar; take it out of the old one.
				if from := engine.byKey[linkedKey]; from != nil && from.Failed == nil && engine.spend() {
					if err := from.Google.Delete(from.State.CalendarID, eventID); err != nil && !errors.Is(err, errGone) {
						stats.problem(values.Name, "it moved, but the old event could not be deleted: "+err.Error())
					}
				}
			}
			stats.ToGoogle++
		default:
			event, err := calendar.Google.Patch(calendar.State.CalendarID, eventID, toEvent(row.ID, key, values, zone))
			if errors.Is(err, errGone) {
				// Deleted in Google while edited here: keep the edit as a new event.
				event, err = calendar.Google.Insert(calendar.State.CalendarID, toEvent(row.ID, key, values, zone))
			}
			if err != nil {
				fail(calendar, row, err)
				continue
			}
			if err := engine.sent(row, values, key, event); err != nil {
				return err
			}
			stats.ToGoogle++
		}
	}
	return nil
}
