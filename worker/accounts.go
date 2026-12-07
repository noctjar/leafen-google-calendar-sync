package main

// The person's calendars and the database's "Account" column.
//
// Each calendar the person adds on the app's page is a CalendarEntry: the
// Google login it is reached through (a slot: google, google2 … google5),
// the calendar, and the name with its emoji ("💼 Work"). Its key is a short
// hash of the login and the calendar, so adding the same calendar again
// finds its rows again. In the database, the calendar is an option of the
// "Account" column with the ID "gcal-<key>", so renaming the option in
// Leafen keeps it working.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"leafen.org/leafen/sdk/app/go/leafen"
)

const (
	maxCalendars    = 20
	accountOptionID = "gcal-"
)

// googleLogins are the Google login slots the manifest declares.
var googleLogins = []string{"google", "google2", "google3", "google4", "google5"}

// CalendarEntry is one calendar the person syncs.
type CalendarEntry struct {
	Key        string `json:"key,omitempty"`
	Login      string `json:"login"`
	CalendarID string `json:"calendarId"`
	Name       string `json:"name"`
}

func calendarKey(login, calendarID string) string {
	sum := sha256.Sum256([]byte(login + "\x00" + calendarID))
	return hex.EncodeToString(sum[:5])
}

func validLogin(login string) bool {
	for _, known := range googleLogins {
		if login == known {
			return true
		}
	}
	return false
}

// optionName is a calendar's name as an option can hold it.
func optionName(name string) string {
	name = strings.Join(strings.Fields(strings.ReplaceAll(name, ",", " ")), " ")
	if name == "" {
		name = "📅 Google"
	}
	return name
}

// normalCalendars gives each entry its key and drops ones that can't sync:
// an unknown login, no calendar, a calendar listed twice, past the limit.
func normalCalendars(entries []CalendarEntry) []CalendarEntry {
	out := []CalendarEntry{}
	seen := map[string]bool{}
	for _, entry := range entries {
		entry.CalendarID = strings.TrimSpace(entry.CalendarID)
		if !validLogin(entry.Login) || entry.CalendarID == "" {
			continue
		}
		entry.Key = calendarKey(entry.Login, entry.CalendarID)
		entry.Name = optionName(entry.Name)
		if seen[entry.Key] || len(out) == maxCalendars {
			continue
		}
		seen[entry.Key] = true
		out = append(out, entry)
	}
	return out
}

// Names people may give the Account column when they add it by hand.
var accountNames = []string{"account", "calendar", "google account"}

// findAccountColumn finds the Account column: a select by one of its names.
func findAccountColumn(columns []leafen.Column) (leafen.Column, bool) {
	for _, wanted := range accountNames {
		for _, column := range columns {
			if normalName(column.Name) == wanted && column.Type == "select" {
				return column, true
			}
		}
	}
	return leafen.Column{}, false
}

// accounts maps the Account column's options to calendar keys.
type accounts struct {
	column leafen.Column
	// key by option ID, and option ID and name by key
	keyOf   map[string]string
	idOf    map[string]string
	nameOf  map[string]string
	names   map[string]string // option names by ID
	planned map[string]string // names of options to make, by key
}

func newAccounts(column leafen.Column, entries []CalendarEntry) *accounts {
	mapped := &accounts{column: column, keyOf: map[string]string{}, idOf: map[string]string{},
		nameOf: map[string]string{}, names: map[string]string{}, planned: map[string]string{}}
	byName := map[string]string{}
	for _, option := range column.Options() {
		mapped.names[option.ID] = option.Name
		byName[strings.TrimSpace(option.Name)] = option.ID
		if key, ok := strings.CutPrefix(option.ID, accountOptionID); ok {
			mapped.keyOf[option.ID], mapped.idOf[key], mapped.nameOf[key] = key, option.ID, option.Name
		}
	}
	for _, entry := range entries {
		if _, ok := mapped.idOf[entry.Key]; ok {
			continue
		}
		if id, ok := byName[entry.Name]; ok && mapped.keyOf[id] == "" {
			// An option the person made with this calendar's name: use it.
			mapped.keyOf[id], mapped.idOf[entry.Key], mapped.nameOf[entry.Key] = entry.Key, id, entry.Name
			continue
		}
		mapped.planned[entry.Key] = entry.Name
	}
	return mapped
}

// read is the calendar key a row's option ID names, or the name of an
// option that is none of the person's calendars.
func (mapped *accounts) read(optionID string) (key, unknown string) {
	if optionID == "" {
		return "", ""
	}
	if key, ok := mapped.keyOf[optionID]; ok {
		return key, ""
	}
	if name := mapped.names[optionID]; name != "" {
		return "", name
	}
	return "", "(a new option)"
}

// added keeps an option the app made in this run.
func (mapped *accounts) added(key, name string) {
	id := accountOptionID + key
	mapped.keyOf[id], mapped.idOf[key], mapped.nameOf[key], mapped.names[id] = key, id, name, name
	delete(mapped.planned, key)
}

// makeOption writes a row's Account as a new option of the column, which
// Leafen adds with the value (as typing a new option in a cell does).
func makeOption(tenancy string, column leafen.Column, rowID, key, name string) error {
	id := accountOptionID + key
	reply, err := leafen.API(leafen.APIRequest{Tenancy: tenancy, Method: "POST", Path: "/database-rows/" + rowID + "/page/values",
		Body: map[string]any{
			"mutationId": newMutationID(),
			"values":     map[string]any{column.ID: map[string]any{"type": "select", "value": id}},
			"options":    map[string]any{column.ID: []map[string]string{{"id": id, "name": name}}},
		}})
	if err != nil {
		return err
	}
	if reply.Status >= 300 {
		return fmt.Errorf("adding the %q option answered %d: %s", name, reply.Status, googleMessage(string(reply.Body)))
	}
	return nil
}

func newMutationID() string {
	random := make([]byte, 12)
	_, _ = rand.Read(random)
	return hex.EncodeToString(random)
}
