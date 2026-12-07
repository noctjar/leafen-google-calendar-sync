package main

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// The fake Google's repeating series: a series is an event with a weekly or
// daily rule ("RRULE:FREQ=WEEKLY;UNTIL=20270101"); its meetings are made
// from it, unless a changed meeting is kept under the meeting's own ID.

func parseStart(at EventTime) (time.Time, bool) {
	if at.Date != "" {
		day, err := time.Parse(dayLayout, at.Date)
		return day, err == nil
	}
	moment, err := time.Parse(time.RFC3339, at.DateTime)
	return moment, err == nil
}

// meetings are a series' meetings starting in [from, to).
func (google *fakeGoogle) meetings(series Event, from, to time.Time) []Event {
	start, ok := parseStart(series.Start)
	if !ok || len(series.Recurrence) == 0 {
		return nil
	}
	end, _ := parseStart(series.End)
	length := end.Sub(start)
	rule := series.Recurrence[0]
	step := 7
	if strings.Contains(rule, "FREQ=DAILY") {
		step = 1
	}
	until := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	if index := strings.Index(rule, "UNTIL="); index >= 0 {
		until, _ = time.Parse("20060102", rule[index+6:index+14])
		until = until.Add(24 * time.Hour)
	}
	out := []Event{}
	for k := 0; k < 5000; k++ {
		at := start.AddDate(0, 0, k*step)
		if !at.Before(to) || !at.Before(until) {
			break
		}
		if at.Before(from) {
			continue
		}
		meeting := series
		meeting.Recurrence, meeting.RecurringEventID = nil, series.ID
		if series.Start.Date != "" {
			meeting.ID = series.ID + "_" + at.Format("20060102")
			meeting.Start = EventTime{Date: at.Format(dayLayout)}
			meeting.End = EventTime{Date: at.Add(length).Format(dayLayout)}
		} else {
			meeting.ID = series.ID + "_" + at.UTC().Format("20060102T150405Z")
			meeting.Start = EventTime{DateTime: at.Format(time.RFC3339), TimeZone: series.Start.TimeZone}
			meeting.End = EventTime{DateTime: at.Add(length).Format(time.RFC3339), TimeZone: series.End.TimeZone}
		}
		meeting.HTMLLink = "https://calendar.google.com/event?eid=" + meeting.ID
		if changed, ok := google.events[meeting.ID]; ok {
			if changed.event.Status == "cancelled" {
				continue
			}
			meeting = changed.event
		}
		out = append(out, meeting)
	}
	return out
}

// find is a kept event, or a meeting of a series made from it.
func (google *fakeGoogle) find(eventID string) (Event, bool) {
	if found, ok := google.events[eventID]; ok {
		return found.event, true
	}
	series, ok := google.events[seriesOf(eventID)]
	if !ok || series.event.Status == "cancelled" {
		return Event{}, false
	}
	planned, _ := meetingTime(eventID)
	for _, meeting := range google.meetings(series.event, planned.Add(-48*time.Hour), planned.Add(48*time.Hour)) {
		if meeting.ID == eventID {
			return meeting, true
		}
	}
	return Event{}, false
}

func (google *fakeGoogle) paged(items []Event, pageToken string) Page {
	sort.Slice(items, func(a, b int) bool { return items[a].ID < items[b].ID })
	offset := 0
	if pageToken != "" {
		offset, _ = strconv.Atoi(strings.TrimPrefix(pageToken, "p"))
	}
	end := offset + google.pageSize
	if end >= len(items) {
		return Page{Items: items[offset:]}
	}
	return Page{Items: items[offset:end], NextPageToken: "p" + strconv.Itoa(end)}
}

func (google *fakeGoogle) Instances(calendarID, seriesID, timeMin, timeMax, pageToken string) (Page, error) {
	google.calls = append(google.calls, "instances")
	if google.fail != nil {
		return Page{}, google.fail
	}
	series, ok := google.events[seriesID]
	if !ok || series.event.Status == "cancelled" {
		return Page{}, errGone
	}
	from, _ := time.Parse(time.RFC3339, timeMin)
	to, _ := time.Parse(time.RFC3339, timeMax)
	return google.paged(google.meetings(series.event, from, to), pageToken), nil
}

func (google *fakeGoogle) Range(calendarID, timeMin, timeMax, pageToken string) (Page, error) {
	google.calls = append(google.calls, "range")
	if google.fail != nil {
		return Page{}, google.fail
	}
	from, _ := time.Parse(time.RFC3339, timeMin)
	to, _ := time.Parse(time.RFC3339, timeMax)
	items := []Event{}
	for _, item := range google.events {
		event := item.event
		if event.Status == "cancelled" || event.RecurringEventID != "" {
			continue
		}
		if len(event.Recurrence) > 0 {
			items = append(items, google.meetings(event, from, to)...)
			continue
		}
		if at, ok := parseStart(event.Start); ok && !at.Before(from) && at.Before(to) {
			items = append(items, event)
		}
	}
	return google.paged(items, pageToken), nil
}
