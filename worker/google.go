package main

// Google Calendar's API through Leafen's relay. Leafen keeps the person's
// Google sign-in and fills {{oauth:google}}; the app never sees the token.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"leafen.org/leafen/sdk/app/go/leafen"
)

const calendarBase = "https://www.googleapis.com/calendar/v3"

// relay reaches an approved address through Leafen (a test replaces it).
var relay = leafen.Relay

// relayGoogle is one Google login slot's calendars.
type relayGoogle struct{ login string }

func googleCall(login, method, path, query string, body any, target any) error {
	address := calendarBase + path
	if query != "" {
		address += "?" + query
	}
	request := leafen.RelayRequest{Method: method, URL: address,
		Headers: map[string]string{"Authorization": "Bearer {{oauth:" + login + "}}", "Accept": "application/json"}}
	if body != nil {
		encoded, _ := json.Marshal(body)
		request.Body, request.Headers["Content-Type"] = string(encoded), "application/json"
	}
	answer, err := relay(request)
	switch {
	case err != nil && (strings.Contains(err.Error(), "OAUTH") || strings.Contains(strings.ToLower(err.Error()), "sign in") || strings.Contains(strings.ToLower(err.Error()), "log in")):
		return errLogin
	case err != nil:
		return fmt.Errorf("could not reach Google Calendar: %v", err)
	case answer.Status == 401:
		return errLogin
	case answer.Status == 410 && method == "GET" && strings.Contains(query, "syncToken="):
		return errSyncExpired
	case answer.Status == 404 || answer.Status == 410:
		return errGone
	case answer.Status == 403 && strings.Contains(answer.Body, "insufficient"):
		return errLogin
	case answer.Status == 400 || answer.Status == 403 && method != "GET":
		return fmt.Errorf("%w: %s", errRejected, googleMessage(answer.Body))
	case answer.Status >= 300:
		return fmt.Errorf("Google Calendar answered %d: %s", answer.Status, googleMessage(answer.Body))
	}
	if target == nil || answer.Body == "" {
		return nil
	}
	return json.Unmarshal([]byte(answer.Body), target)
}

// googleMessage is the message in Google's error answer, kept short.
func googleMessage(body string) string {
	parsed := struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}{}
	if json.Unmarshal([]byte(body), &parsed) == nil && parsed.Error.Message != "" {
		body = parsed.Error.Message
	}
	if len(body) > 200 {
		body = body[:200]
	}
	return body
}

func eventsPath(calendarID string) string {
	return "/calendars/" + url.PathEscape(calendarID) + "/events"
}

func (google relayGoogle) List(calendarID, syncToken, pageToken string) (Page, error) {
	query := url.Values{}
	query.Set("maxResults", "250")
	query.Set("showDeleted", "true")
	if syncToken != "" {
		query.Set("syncToken", syncToken)
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	answer := struct {
		Items         []Event `json:"items"`
		NextPageToken string  `json:"nextPageToken"`
		NextSyncToken string  `json:"nextSyncToken"`
	}{}
	if err := googleCall(google.login, "GET", eventsPath(calendarID), query.Encode(), nil, &answer); err != nil {
		return Page{}, err
	}
	return Page{Items: answer.Items, NextPageToken: answer.NextPageToken, NextSyncToken: answer.NextSyncToken}, nil
}

// conferenceQuery lets Google read and make Meet links. Without it Google
// ignores conferenceData. A patch without conferenceData keeps the Meet.
const conferenceQuery = "conferenceDataVersion=1"

// Instances lists a repeating series' meetings between two moments.
func (google relayGoogle) Instances(calendarID, seriesID, timeMin, timeMax, pageToken string) (Page, error) {
	query := url.Values{}
	query.Set("maxResults", "250")
	query.Set("timeMin", timeMin)
	query.Set("timeMax", timeMax)
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	return google.page(eventsPath(calendarID)+"/"+url.PathEscape(seriesID)+"/instances", query)
}

// Range lists the events between two moments, each repeating meeting on its own.
func (google relayGoogle) Range(calendarID, timeMin, timeMax, pageToken string) (Page, error) {
	query := url.Values{}
	query.Set("maxResults", "250")
	query.Set("singleEvents", "true")
	query.Set("timeMin", timeMin)
	query.Set("timeMax", timeMax)
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	return google.page(eventsPath(calendarID), query)
}

func (google relayGoogle) page(path string, query url.Values) (Page, error) {
	answer := struct {
		Items         []Event `json:"items"`
		NextPageToken string  `json:"nextPageToken"`
	}{}
	if err := googleCall(google.login, "GET", path, query.Encode(), nil, &answer); err != nil {
		return Page{}, err
	}
	return Page{Items: answer.Items, NextPageToken: answer.NextPageToken}, nil
}

func (google relayGoogle) Insert(calendarID string, body map[string]any) (Event, error) {
	event := Event{}
	err := googleCall(google.login, "POST", eventsPath(calendarID), conferenceQuery, body, &event)
	return event, err
}

func (google relayGoogle) Patch(calendarID, eventID string, body map[string]any) (Event, error) {
	event := Event{}
	err := googleCall(google.login, "PATCH", eventsPath(calendarID)+"/"+url.PathEscape(eventID), conferenceQuery, body, &event)
	return event, err
}

func (google relayGoogle) Get(calendarID, eventID string) (Event, error) {
	event := Event{}
	err := googleCall(google.login, "GET", eventsPath(calendarID)+"/"+url.PathEscape(eventID), "", nil, &event)
	return event, err
}

func (google relayGoogle) Delete(calendarID, eventID string) error {
	return googleCall(google.login, "DELETE", eventsPath(calendarID)+"/"+url.PathEscape(eventID), "", nil, nil)
}

// Calendar is one calendar on the person's list.
type Calendar struct {
	ID         string `json:"id"`
	Summary    string `json:"summary"`
	Primary    bool   `json:"primary"`
	AccessRole string `json:"accessRole"`
	TimeZone   string `json:"timeZone"`
}

// writableCalendars lists the calendars the person may add events to.
func writableCalendars(login string) ([]Calendar, error) {
	answer := struct {
		Items []Calendar `json:"items"`
	}{}
	if err := googleCall(login, "GET", "/users/me/calendarList", "minAccessRole=writer&maxResults=250", nil, &answer); err != nil {
		return nil, err
	}
	return answer.Items, nil
}
