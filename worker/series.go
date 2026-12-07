package main

// Repeating series. Each meeting of a series is a row of its own, from 30
// days back to WindowEnd (90 days ahead), as Google Calendar shows them.
//
// Google's change list gives a series as one event with its rules. The
// sync queues the series and makes its meetings' rows from Google's list
// of its meetings (expandSeries); a meeting that is no longer there goes
// to the trash. One changed meeting comes in the change list by itself
// and updates its row. Once a day, the window moves on: the meetings of
// the new days are listed and made (refill).
//
// A meeting's Google ID is the series' ID, "_", and when it was planned
// (20261208T170000Z, or 20261208 for an all-day series).

import (
	"errors"
	"strings"
	"time"
)

const (
	windowBackDays  = 30
	windowAheadDays = 90
)

// SeriesJob is a series whose meetings are still to be made.
type SeriesJob struct {
	ID        string   `json:"id"`
	PageToken string   `json:"pageToken,omitempty"`
	Seen      []string `json:"seen,omitempty"` // meetings found on earlier pages
}

func (engine *Engine) windowStart() string {
	day := engine.Now.UTC().AddDate(0, 0, -windowBackDays)
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
}

func (engine *Engine) windowEnd() string {
	day := engine.Now.UTC().AddDate(0, 0, windowAheadDays)
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
}

// startOf is when an event starts (an all-day event: its day, in UTC).
func startOf(event Event) (time.Time, bool) {
	if event.Start.Date != "" {
		at, err := time.Parse(dayLayout, event.Start.Date)
		return at, err == nil
	}
	at, err := time.Parse(time.RFC3339, event.Start.DateTime)
	return at, err == nil
}

// meetingTime is when a meeting was planned, read from its Google ID.
func meetingTime(eventID string) (time.Time, bool) {
	index := strings.LastIndexByte(eventID, '_')
	if index < 0 {
		return time.Time{}, false
	}
	planned := eventID[index+1:]
	for _, layout := range []string{"20060102T150405Z", "20060102"} {
		if at, err := time.Parse(layout, planned); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// seriesOf is the series a meeting's Google ID belongs to ("" for none).
func seriesOf(eventID string) string {
	if _, ok := meetingTime(eventID); !ok {
		return ""
	}
	return eventID[:strings.LastIndexByte(eventID, '_')]
}

func within(at time.Time, from, to string) bool {
	start, _ := time.Parse(time.RFC3339, from)
	end, _ := time.Parse(time.RFC3339, to)
	return !at.Before(start) && at.Before(end)
}

// inWindow says a meeting is one the window holds.
func (engine *Engine) inWindow(event Event) bool {
	at, ok := startOf(event)
	if !ok {
		return false
	}
	return within(at, engine.windowStart(), engine.windowEnd())
}

func (engine *Engine) indexSeries(calendar, eventID string, row *Row) {
	if series := seriesOf(eventID); series != "" {
		key := googleKey(calendar, series)
		engine.seriesRows[key] = append(engine.seriesRows[key], row)
	}
}

// queueSeries asks for a series' meetings to be made (again).
func (engine *Engine) queueSeries(calendar *CalendarSync, seriesID string) {
	state := calendar.State
	for index := range state.Series {
		if state.Series[index].ID == seriesID {
			state.Series[index] = SeriesJob{ID: seriesID} // changed again: start over
			return
		}
	}
	state.Series = append(state.Series, SeriesJob{ID: seriesID})
}

// queueOldSeries queues, once, the series kept as one row before 0.4.0,
// and marks the rows still waiting so the push leaves them.
func (engine *Engine) queueOldSeries(calendar *CalendarSync, rows []Row) {
	if !calendar.State.SeriesReady {
		for index := range rows {
			row := &rows[index]
			key, id := engine.linked(row)
			if row.GoogleID != "" && key == calendar.Key && row.Values.Repeats && seriesOf(id) == "" {
				engine.queueSeries(calendar, id)
			}
		}
		calendar.State.SeriesReady = true
	}
	for _, job := range calendar.State.Series {
		if row := engine.byGoogle[googleKey(calendar.Key, job.ID)]; row != nil {
			engine.oldSeries[row.ID] = true
		}
	}
}

// dropSeries trashes the meetings of a series deleted in Google.
func (engine *Engine) dropSeries(calendar *CalendarSync, seriesID string, stats *Stats) error {
	state := calendar.State
	for index := range state.Series {
		if state.Series[index].ID == seriesID {
			state.Series = append(state.Series[:index], state.Series[index+1:]...)
			break
		}
	}
	key := googleKey(calendar.Key, seriesID)
	for _, row := range engine.seriesRows[key] {
		if engine.byID[row.ID] != nil {
			if err := engine.trash(calendar, row, stats); err != nil {
				return err
			}
		}
	}
	delete(engine.seriesRows, key)
	return nil
}

// expandSeries makes the rows of the queued series' meetings in the window.
func (engine *Engine) expandSeries(calendar *CalendarSync, stats *Stats) error {
	state := calendar.State
	from := engine.windowStart()
	for len(state.Series) > 0 {
		job := &state.Series[0]
		if !engine.spend() {
			stats.More = true
			return nil
		}
		page, err := calendar.Google.Instances(state.CalendarID, job.ID, from, state.WindowEnd, job.PageToken)
		if errors.Is(err, errGone) {
			if err := engine.dropSeries(calendar, job.ID, stats); err != nil {
				return err
			}
			if err := engine.trash(calendar, engine.byGoogle[googleKey(calendar.Key, job.ID)], stats); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, id := range job.Seen {
			seen[id] = true
		}
		for _, meeting := range page.Items {
			if engine.calls >= engine.Budget {
				// Out of calls mid-page: the next run reads this page again.
				stats.More = true
				return nil
			}
			if meeting.Status == "cancelled" || skipped(meeting) {
				continue
			}
			if meeting.RecurringEventID == "" {
				meeting.RecurringEventID = job.ID
			}
			if !seen[meeting.ID] {
				seen[meeting.ID] = true
				job.Seen = append(job.Seen, meeting.ID)
			}
			if err := engine.upsert(calendar, meeting, engine.byGoogle[googleKey(calendar.Key, meeting.ID)], stats); err != nil {
				return err
			}
		}
		if page.NextPageToken != "" {
			job.PageToken = page.NextPageToken
			continue
		}
		// Done: meetings in the window Google no longer has go to the trash,
		// and so does the series' old single row.
		for _, row := range engine.seriesRows[googleKey(calendar.Key, job.ID)] {
			_, id := engine.linked(row)
			at, _ := meetingTime(id)
			if engine.byID[row.ID] != nil && !seen[id] && within(at, from, state.WindowEnd) {
				if err := engine.trash(calendar, row, stats); err != nil {
					return err
				}
			}
		}
		if old := engine.byGoogle[googleKey(calendar.Key, job.ID)]; old != nil {
			if err := engine.trash(calendar, old, stats); err != nil {
				return err
			}
		}
		state.Series = state.Series[1:]
	}
	return nil
}

// refill moves the window on, once a day: the meetings of the new days.
func (engine *Engine) refill(calendar *CalendarSync, stats *Stats) error {
	state := calendar.State
	if state.RefillTo == "" {
		current, _ := time.Parse(time.RFC3339, state.WindowEnd)
		next, _ := time.Parse(time.RFC3339, engine.windowEnd())
		if next.Sub(current) < 24*time.Hour {
			return nil
		}
		state.RefillTo = engine.windowEnd()
	}
	for {
		if !engine.spend() {
			stats.More = true
			return nil
		}
		page, err := calendar.Google.Range(state.CalendarID, state.WindowEnd, state.RefillTo, state.RefillToken)
		if err != nil {
			return err
		}
		for _, meeting := range page.Items {
			if engine.calls >= engine.Budget {
				stats.More = true
				return nil
			}
			// Other events came in the change list already.
			if meeting.RecurringEventID == "" || meeting.Status == "cancelled" || skipped(meeting) {
				continue
			}
			if err := engine.upsert(calendar, meeting, engine.byGoogle[googleKey(calendar.Key, meeting.ID)], stats); err != nil {
				return err
			}
		}
		if page.NextPageToken != "" {
			state.RefillToken = page.NextPageToken
			continue
		}
		state.WindowEnd, state.RefillTo, state.RefillToken = state.RefillTo, "", ""
		return nil
	}
}
