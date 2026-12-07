// Google Calendar Sync: a Leafen app worker that keeps each person's Google
// Calendar and their private Leafen "Google Calendar" database in step.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"leafen.org/leafen/sdk/app/go/leafen"
)

// A worker run has 200 host calls. The engine may use this many for Google
// calls, new rows and trashed rows; the rest read the table, keep state and
// write the batched updates.
const engineBudget = 140

// run is what every trigger gives: an action, or the per-person schedule.
type run struct {
	Tenancy string `json:"tenancy"`
	Person  string `json:"person"`
}

func storageGet(tenancy, key string, target any) error {
	reply, err := leafen.API(leafen.APIRequest{Tenancy: tenancy, Method: "POST", Path: "/app-storage",
		Body: map[string]any{"command": "get", "key": key}})
	if err != nil {
		return err
	}
	if reply.Status >= 300 {
		return fmt.Errorf("reading %s answered %d", key, reply.Status)
	}
	stored := struct {
		Value json.RawMessage `json:"value"`
	}{}
	if err := json.Unmarshal(reply.Body, &stored); err != nil || len(stored.Value) == 0 || string(stored.Value) == "null" {
		return nil
	}
	return json.Unmarshal(stored.Value, target)
}

func storageSet(tenancy, key string, value any) error {
	reply, err := leafen.API(leafen.APIRequest{Tenancy: tenancy, Method: "POST", Path: "/app-storage",
		Body: map[string]any{"command": "set", "key": key, "value": value}})
	if err != nil {
		return err
	}
	if reply.Status >= 300 {
		return fmt.Errorf("saving %s answered %d", key, reply.Status)
	}
	return nil
}

// Settings are what the person picks on the app's page.
type Settings struct {
	// Calendars are synced in this order; the first is where rows without
	// an Account go.
	Calendars []CalendarEntry `json:"calendars,omitempty"`
	// CalendarID is the one calendar of versions before 0.3.0.
	CalendarID string `json:"calendarId,omitempty"`
	TimeZone   string `json:"timeZone"`
	Paused     bool   `json:"paused"`
}

// State is what the sync keeps between runs, in the person's store.
type State struct {
	Calendars map[string]*CalendarState `json:"calendars,omitempty"`
	// PlainKey is the calendar whose rows keep a bare Google ID: the one
	// calendar of earlier versions, or the first one added.
	PlainKey         string `json:"plainKey,omitempty"`
	LastRun          string `json:"lastRun,omitempty"`
	LastScheduledRun string `json:"lastScheduledRun,omitempty"`
	LastError        string `json:"lastError,omitempty"`
	LastStats        Stats  `json:"lastStats"`
	// LoginNotices are the logins whose broken sign-in was told, so the
	// notice isn't repeated every 5 minutes.
	LoginNotices map[string]bool `json:"loginNotices,omitempty"`

	// The one calendar's state of versions before 0.3.0, moved into
	// Calendars on the first run.
	CalendarID string `json:"calendarId,omitempty"`
	TimeZone   string `json:"timeZone,omitempty"`
	SyncToken  string `json:"syncToken,omitempty"`
	PageToken  string `json:"pageToken,omitempty"`
	Initial    bool   `json:"initial,omitempty"`
	Cutoff     string `json:"cutoff,omitempty"`
}

// upgrade moves a single-calendar setup from before 0.3.0 into the lists,
// keeping its sync tokens so nothing is read again.
func upgrade(settings *Settings, state *State) bool {
	if len(settings.Calendars) > 0 || settings.CalendarID == "" {
		return false
	}
	calendarID := settings.CalendarID
	if state.CalendarID != "" {
		calendarID = state.CalendarID // fixed at the first sync
	}
	entry := CalendarEntry{Login: "google", CalendarID: calendarID, Name: "📅 Google"}
	entry.Key = calendarKey(entry.Login, entry.CalendarID)
	settings.Calendars, settings.CalendarID = []CalendarEntry{entry}, ""
	if state.Calendars == nil {
		state.Calendars = map[string]*CalendarState{}
	}
	state.Calendars[entry.Key] = &CalendarState{CalendarID: calendarID, SyncToken: state.SyncToken,
		PageToken: state.PageToken, Initial: state.Initial, Cutoff: state.Cutoff}
	state.PlainKey = entry.Key
	state.CalendarID, state.TimeZone, state.SyncToken, state.PageToken, state.Initial, state.Cutoff = "", "", "", "", false, ""
	return true
}

// syncOnce runs the sync for the person and keeps what happened.
func syncOnce(call run, fromSchedule bool) (State, Settings, error) {
	state := State{}
	_ = storageGet(call.Tenancy, "state", &state)
	settings := Settings{}
	_ = storageGet(call.Tenancy, "settings", &settings)
	if upgrade(&settings, &state) {
		if err := storageSet(call.Tenancy, "settings", settings); err != nil {
			return state, settings, err
		}
	}
	settings.Calendars = normalCalendars(settings.Calendars)
	if len(settings.Calendars) == 0 {
		// Nothing picked yet: the person hasn't set the app up.
		if fromSchedule {
			return state, settings, nil
		}
		return state, settings, errors.New("Add a Google calendar on the app's page first.")
	}
	if fromSchedule && settings.Paused {
		return state, settings, nil
	}
	if state.Calendars == nil {
		state.Calendars = map[string]*CalendarState{}
	}
	if state.LoginNotices == nil {
		state.LoginNotices = map[string]bool{}
	}

	store, err := newTableStore(call.Tenancy)
	if err != nil {
		return state, settings, err
	}
	store.useCalendars(settings.Calendars)
	engine := &Engine{Store: store, Now: time.Now().UTC(), Budget: engineBudget,
		PlainKey: state.PlainKey, NoMeet: !store.meet, NoAccount: store.accounts == nil}
	for _, entry := range settings.Calendars {
		calendarState := state.Calendars[entry.Key]
		if calendarState == nil {
			calendarState = &CalendarState{}
			state.Calendars[entry.Key] = calendarState
		}
		calendarState.CalendarID, calendarState.TimeZone, calendarState.LastError = entry.CalendarID, settings.TimeZone, ""
		engine.Calendars = append(engine.Calendars, &CalendarSync{Key: entry.Key, Google: relayGoogle{login: entry.Login}, State: calendarState})
	}
	stats, runErr := engine.Run()
	if state.PlainKey == "" {
		state.PlainKey = engine.PlainKey
	}
	state.LastRun = time.Now().UTC().Format(time.RFC3339)
	if fromSchedule {
		state.LastScheduledRun = state.LastRun
	}
	state.LastStats = stats
	state.LastError = ""

	// Each calendar's own problem; a sign-in problem is told once per login.
	failedLogins := map[string]bool{}
	failures := []string{}
	for index, calendar := range engine.Calendars {
		entry := settings.Calendars[index]
		if calendar.Failed == nil {
			continue
		}
		message := calendar.Failed.Error()
		if errors.Is(calendar.Failed, errLogin) {
			message = "Google needs you to sign in again. Open the app and connect this Google account again."
			failedLogins[entry.Login] = true
		}
		calendar.State.LastError = message
		failures = append(failures, entry.Name+": "+message)
		leafen.Log("sync " + entry.Name + ": " + calendar.Failed.Error())
	}
	for login := range failedLogins {
		if !state.LoginNotices[login] {
			_ = leafen.Notify(leafen.NoticeRequest{Person: call.Person, Tenancy: call.Tenancy,
				Text: "Google Calendar Sync: sign in to Google again for some of your calendars."})
			state.LoginNotices[login] = true
		}
	}
	for login := range state.LoginNotices {
		if !failedLogins[login] {
			delete(state.LoginNotices, login)
		}
	}
	for _, notice := range stats.Notices {
		_ = leafen.Notify(leafen.NoticeRequest{Person: call.Person, Tenancy: call.Tenancy, Text: "Google Calendar Sync: " + notice})
	}
	switch {
	case runErr != nil:
		state.LastError = runErr.Error()
		leafen.Log("sync: " + runErr.Error())
	case len(failures) > 0:
		state.LastError = strings.Join(failures, " ")
	case len(stats.Notices) > 0:
		state.LastError = strings.Join(stats.Notices, " ")
	case len(stats.Problems) > 0:
		state.LastError = "Some rows did not sync. Fix them and they sync on the next run: " + strings.Join(stats.Problems, "; ")
	case store.accountProblem != "":
		state.LastError = store.accountProblem
	case store.meetProblem != "":
		state.LastError = store.meetProblem
	case len(settings.Calendars) > 1 && store.accounts == nil:
		state.LastError = "Add a Select property named \"Account\" to your calendar, so each event shows and picks its calendar. Until then, new events go to " + settings.Calendars[0].Name + "."
	}
	if err := storageSet(call.Tenancy, "state", state); err != nil {
		leafen.Log("keeping state: " + err.Error())
	}
	if runErr == nil && len(failures) == len(engine.Calendars) && len(failures) > 0 {
		runErr = errors.New(state.LastError)
	}
	return state, settings, runErr
}

//go:wasmexport sync
func sync() int32 {
	call := run{}
	if err := leafen.InputJSON(&call); err != nil {
		return leafen.Fail("The input is not JSON.")
	}
	if call.Person == "" {
		return 0 // not a run for a person: nothing to sync
	}
	// A scheduled run that fails tries again later on its own; failing
	// here would only repeat the same problem four more times.
	_, _, _ = syncOnce(call, true)
	return 0
}

//go:wasmexport syncNow
func syncNow() int32 {
	call := run{}
	if err := leafen.InputJSON(&call); err != nil {
		return leafen.Fail("The input is not JSON.")
	}
	state, settings, err := syncOnce(call, false)
	if err != nil {
		return leafen.Fail(state.LastErrorOr(err))
	}
	_ = leafen.OutputJSON(state.Public(settings))
	return 0
}

//go:wasmexport status
func status() int32 {
	call := run{}
	if err := leafen.InputJSON(&call); err != nil {
		return leafen.Fail("The input is not JSON.")
	}
	state := State{}
	_ = storageGet(call.Tenancy, "state", &state)
	settings := Settings{}
	_ = storageGet(call.Tenancy, "settings", &settings)
	upgrade(&settings, &state)
	settings.Calendars = normalCalendars(settings.Calendars)
	_ = leafen.OutputJSON(state.Public(settings))
	return 0
}

//go:wasmexport calendars
func calendars() int32 {
	call := struct {
		Input struct {
			Login string `json:"login"`
		} `json:"input"`
	}{}
	_ = leafen.InputJSON(&call)
	login := call.Input.Login
	if login == "" {
		login = "google"
	}
	if !validLogin(login) {
		return leafen.Fail("That is not one of the app's Google sign-ins.")
	}
	list, err := writableCalendars(login)
	if errors.Is(err, errLogin) {
		return leafen.Fail("Connect this Google account first.")
	}
	if err != nil {
		return leafen.Fail(err.Error())
	}
	_ = leafen.OutputJSON(map[string]any{"calendars": list})
	return 0
}

// LastErrorOr is the error as the person reads it.
func (state State) LastErrorOr(err error) string {
	if state.LastError != "" {
		return state.LastError
	}
	return err.Error()
}

// Public is the state without the tokens, with each calendar's own.
func (state State) Public(settings Settings) map[string]any {
	calendars := []map[string]any{}
	importing := false
	for _, entry := range settings.Calendars {
		item := map[string]any{"key": entry.Key, "login": entry.Login, "calendarId": entry.CalendarID, "name": entry.Name}
		if calendarState := state.Calendars[entry.Key]; calendarState != nil {
			item["lastError"] = calendarState.LastError
			item["importing"] = calendarState.Initial || calendarState.PageToken != "" || len(calendarState.Series) > 0
			importing = importing || item["importing"] == true
		} else {
			item["importing"] = true
			importing = true
		}
		calendars = append(calendars, item)
	}
	return map[string]any{
		"calendars":        calendars,
		"lastRun":          state.LastRun,
		"lastScheduledRun": state.LastScheduledRun,
		"lastError":        state.LastError,
		"lastStats":        state.LastStats,
		"importing":        importing && state.LastRun != "",
	}
}

func main() {}
