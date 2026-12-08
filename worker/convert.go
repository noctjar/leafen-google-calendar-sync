package main

// Turning Google Calendar events into Leafen row values and back, and the
// fingerprint that says whether a row changed since the last sync.

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// EventTime is Google's start or end: a day for an all-day event, or a
// moment for a timed one.
type EventTime struct {
	Date     string `json:"date,omitempty"`
	DateTime string `json:"dateTime,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
}

// Event is the part of a Google Calendar event the sync uses.
type Event struct {
	ID               string      `json:"id"`
	Status           string      `json:"status"`
	Summary          string      `json:"summary"`
	Location         string      `json:"location"`
	Description      string      `json:"description"`
	Start            EventTime   `json:"start"`
	End              EventTime   `json:"end"`
	Updated          string      `json:"updated"`
	HTMLLink         string      `json:"htmlLink"`
	Recurrence       []string    `json:"recurrence"`
	RecurringEventID string      `json:"recurringEventId"`
	EventType        string      `json:"eventType"`
	HangoutLink      string      `json:"hangoutLink"`
	Attendees        []Attendee  `json:"attendees"`
	Conference       *Conference `json:"conferenceData"`
	Extended         struct {
		Private map[string]string `json:"private"`
	} `json:"extendedProperties"`
}

// Attendee is one guest of an event (or the person, Self; or a room, Resource).
type Attendee struct {
	Email    string `json:"email"`
	Self     bool   `json:"self"`
	Resource bool   `json:"resource"`
}

// hasGuests says an event has people on it other than the person.
func hasGuests(event Event) bool {
	for _, attendee := range event.Attendees {
		if !attendee.Self && !attendee.Resource {
			return true
		}
	}
	return false
}

// Conference is the part of Google's conferenceData the sync reads: the
// Meet's join links, or the request Google is still working on.
type Conference struct {
	Solution struct {
		Key struct {
			Type string `json:"type"`
		} `json:"key"`
	} `json:"conferenceSolution"`
	EntryPoints []struct {
		Type string `json:"entryPointType"`
		URI  string `json:"uri"`
	} `json:"entryPoints"`
	CreateRequest *struct {
		Key struct {
			Type string `json:"type"`
		} `json:"conferenceSolutionKey"`
		Status struct {
			Code string `json:"statusCode"`
		} `json:"status"`
	} `json:"createRequest"`
}

const meetType = "hangoutsMeet"

// meet says whether the event has a Google Meet (or one on its way), and
// its join link once Google has made it.
func meet(event Event) (bool, string) {
	if event.HangoutLink != "" {
		return true, event.HangoutLink
	}
	conference := event.Conference
	if conference == nil {
		return false, ""
	}
	if conference.Solution.Key.Type == meetType {
		for _, entry := range conference.EntryPoints {
			if entry.Type == "video" && entry.URI != "" {
				return true, entry.URI
			}
		}
	}
	if request := conference.CreateRequest; request != nil && request.Key.Type == meetType && request.Status.Code == "pending" {
		return true, ""
	}
	return false, ""
}

// Values are the row's synced values, as the sync reads and writes them.
type Values struct {
	Name     string
	Start    string // a day (2026-12-07) or a moment (2026-12-07T10:00:00-07:00)
	End      string // empty when the event has no end of its own
	TimeZone string
	Location string
	Notes    string
	Status   string // Confirmed, Tentative or Cancelled
	Repeats  bool
	Meet     bool   // "Add Google Meet": the event has, or should get, a Meet
	MeetLink string // the Meet's join link, filled in from Google
	// Account is the key of the calendar the row belongs in ("" for none
	// set yet). It is not part of the fingerprint: a move is seen by the
	// Google ID naming another calendar.
	Account string
}

// Row is a row of the person's calendar database.
type Row struct {
	ID         string
	Values     Values
	GoogleID   string
	GoogleLink string
	SyncCheck  string
	UpdatedAt  string
	CreatedAt  string
	// AccountUnknown is the name of an Account option that is none of the
	// person's calendars (made by hand in Leafen).
	AccountUnknown string
}

const (
	statusConfirmed = "Confirmed"
	statusTentative = "Tentative"
	statusCancelled = "Cancelled"
	dayLayout       = "2006-01-02"
)

// skipped says the sync leaves an event alone: Google's special events
// (birthdays, focus time, out of office, working location, from Gmail),
// which Google doesn't let an app edit the same way.
func skipped(event Event) bool {
	return event.EventType != "" && event.EventType != "default"
}

// fromEvent is the row values a Google event becomes.
func fromEvent(event Event) Values {
	values := Values{
		Name:     strings.TrimSpace(event.Summary),
		Location: event.Location,
		Notes:    event.Description,
		Status:   statusConfirmed,
		Repeats:  len(event.Recurrence) > 0 || event.RecurringEventID != "",
	}
	if event.Status == "tentative" {
		values.Status = statusTentative
	}
	values.Meet, values.MeetLink = meet(event)
	if event.Start.Date != "" {
		// Google's all-day end is the day after the last day; Leafen's end is the last day.
		values.Start = event.Start.Date
		if last, ok := addDays(event.End.Date, -1); ok && last > event.Start.Date {
			values.End = last
		}
		return values
	}
	values.Start = event.Start.DateTime
	values.TimeZone = event.Start.TimeZone
	if event.End.DateTime != "" && event.End.DateTime != event.Start.DateTime {
		values.End = event.End.DateTime
	}
	return values
}

// toEvent is the Google event body a row becomes in a calendar. defaultZone
// names the zone of a time written without an offset.
func toEvent(rowID, calendar string, values Values, defaultZone string) map[string]any {
	body := map[string]any{
		"summary":     values.Name,
		"location":    values.Location,
		"description": values.Notes,
		"status":      "confirmed",
		"extendedProperties": map[string]any{
			"private": map[string]string{"leafenRow": rowID},
		},
	}
	if values.Status == statusTentative {
		body["status"] = "tentative"
	}
	if values.Meet && values.MeetLink == "" {
		// Ask Google to make a Meet. The same row in the same calendar always
		// sends the same request ID, so a retry never makes a second meeting.
		body["conferenceData"] = map[string]any{
			"createRequest": map[string]any{
				"requestId":             "leafen-meet-" + rowID + "-" + calendar,
				"conferenceSolutionKey": map[string]string{"type": meetType},
			},
		}
	}
	start, end := eventTimes(values, defaultZone)
	body["start"], body["end"] = start, end
	return body
}

// eventTimes is a row's When as Google's start and end.
func eventTimes(values Values, defaultZone string) (EventTime, EventTime) {
	if isDay(values.Start) {
		last := values.End
		if !isDay(last) || last < values.Start {
			last = values.Start
		}
		after, _ := addDays(last, 1)
		return EventTime{Date: values.Start}, EventTime{Date: after}
	}
	zone := values.TimeZone
	if zone == "" {
		zone = defaultZone
	}
	start := EventTime{DateTime: normalizeClock(values.Start), TimeZone: zone}
	endText := values.End
	if endText == "" || isDay(endText) {
		endText = plusHour(values.Start)
	}
	return start, EventTime{DateTime: normalizeClock(endText), TimeZone: zone}
}

// fingerprint is a short hash of the values a person can change, written
// so that two ways of writing the same moment hash the same.
func fingerprint(values Values) string {
	end := values.End
	if end == "" {
		end = values.Start
	}
	parts := []string{
		strings.TrimSpace(values.Name),
		moment(values.Start),
		moment(end),
		strings.TrimSpace(values.Location),
		strings.TrimSpace(values.Notes),
		strings.ToLower(values.Status),
	}
	// Meet parts only when there is a Meet, so rows synced before Meet
	// support keep their fingerprint and don't all look changed.
	if values.Meet || strings.TrimSpace(values.MeetLink) != "" {
		parts = append(parts, strconv.FormatBool(values.Meet), strings.TrimSpace(values.MeetLink))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:8])
}

// moment writes a day as itself and a moment as UTC, so offsets don't matter.
func moment(text string) string {
	text = strings.TrimSpace(text)
	if text == "" || isDay(text) {
		return text
	}
	if at, err := time.Parse(time.RFC3339, normalizeClock(text)); err == nil {
		return at.UTC().Format(time.RFC3339)
	}
	return normalizeClock(text)
}

func isDay(text string) bool {
	_, err := time.Parse(dayLayout, text)
	return err == nil
}

func addDays(day string, days int) (string, bool) {
	at, err := time.Parse(dayLayout, day)
	if err != nil {
		return "", false
	}
	return at.AddDate(0, 0, days).Format(dayLayout), true
}

// normalizeClock writes 2026-12-07 10:00 or 2026-12-07T10:00 as
// 2026-12-07T10:00:00, keeping an offset when there is one.
func normalizeClock(text string) string {
	text = strings.Replace(strings.TrimSpace(text), " ", "T", 1)
	if len(text) == len("2006-01-02T15:04") {
		return text + ":00"
	}
	if len(text) > 16 && text[16] != ':' && (text[16] == 'Z' || text[16] == '+' || text[16] == '-') {
		return text[:16] + ":00" + text[16:]
	}
	return text
}

// plusHour is an hour after a moment, as a timed event without an end lasts.
func plusHour(text string) string {
	clock := normalizeClock(text)
	if at, err := time.Parse(time.RFC3339, clock); err == nil {
		return at.Add(time.Hour).Format(time.RFC3339)
	}
	if at, err := time.Parse("2006-01-02T15:04:05", clock); err == nil {
		return at.Add(time.Hour).Format("2006-01-02T15:04:05")
	}
	return clock
}

// endsBefore says the event ended before the cutoff day: the first sync
// leaves out events older than that.
func endsBefore(event Event, cutoff time.Time) bool {
	if len(event.Recurrence) > 0 {
		for _, rule := range event.Recurrence {
			index := strings.Index(rule, "UNTIL=")
			if index < 0 {
				continue
			}
			until := rule[index+6:]
			if len(until) >= 8 {
				if at, err := time.Parse("20060102", until[:8]); err == nil {
					return at.Before(cutoff)
				}
			}
		}
		return false
	}
	if event.End.Date != "" {
		at, err := time.Parse(dayLayout, event.End.Date)
		return err == nil && at.Before(cutoff)
	}
	at, err := time.Parse(time.RFC3339, event.End.DateTime)
	return err == nil && at.Before(cutoff)
}

// newer says Google's change came after Leafen's.
func newer(googleUpdated, leafenUpdated string) bool {
	google, err := time.Parse(time.RFC3339, googleUpdated)
	if err != nil {
		return true
	}
	leafen, err := time.Parse(time.RFC3339, leafenUpdated)
	if err != nil {
		return true
	}
	return google.After(leafen)
}
