package main

// The person's calendar database, through the SDK's table helper.

import (
	"sort"
	"strings"

	"leafen.org/leafen/sdk/app/go/leafen"
)

const (
	columnName     = "Name"
	columnWhen     = "When"
	columnLocation = "Location"
	columnNotes    = "Notes"
	columnStatus   = "Status"
	columnRepeats  = "Repeats"
	columnMeet     = "Add Google Meet"
	columnMeetLink = "Meet link"
	columnLink     = "Google link"
	columnGoogleID = "Google ID"
	columnCheck    = "Sync check"
)

type tableStore struct {
	table *leafen.Table
	// meet says the database has the Meet columns. A database made before
	// version 0.2.0 may lack them: then the sync leaves them out, since
	// writing a missing column fails the whole write.
	meet bool
	// The Meet columns as the person named them, and what's wrong with
	// them for the app page to say.
	meetColumn, linkColumn, meetProblem string
	pending                             map[string]map[string]any
	order                               []string
	// accounts is the Account column (nil when the database has none), and
	// waiting the rows whose calendar's option Flush must make first.
	accounts       *accounts
	waiting        map[string]string
	accountProblem string
}

func newTableStore(tenancy string) (*tableStore, error) {
	table, err := leafen.OpenTable(tenancy, "events")
	if err != nil {
		return nil, err
	}
	store := &tableStore{table: table, pending: map[string]map[string]any{}}
	store.meetColumn, store.linkColumn, store.meetProblem = findMeetColumns(table.Columns)
	store.meet = store.meetColumn != "" && store.linkColumn != ""
	store.waiting = map[string]string{}
	return store, nil
}

// useCalendars maps the Account column's options to the person's calendars.
func (store *tableStore) useCalendars(entries []CalendarEntry) {
	if column, ok := findAccountColumn(store.table.Columns); ok {
		store.accounts = newAccounts(column, entries)
	}
}

// account is the option name a calendar's rows take, or false while its
// option is still to be made.
func (store *tableStore) account(key string) (string, bool) {
	name, ok := store.accounts.nameOf[key]
	return name, ok
}

func (store *tableStore) All() ([]Row, error) {
	rows := []Row{}
	for item, err := range store.table.Rows(leafen.Query{}) {
		if err != nil {
			return nil, err
		}
		date := struct {
			Start    string `json:"start"`
			End      string `json:"end"`
			TimeZone string `json:"timeZone"`
		}{}
		_ = item.Value(columnWhen, &date)
		values := Values{}
		if store.meet {
			values.Meet, values.MeetLink = item.Checkbox(store.meetColumn), item.Text(store.linkColumn)
		}
		var unknown string
		if store.accounts != nil {
			var optionID string
			if item.Value(store.accounts.column.Name, &optionID) != nil {
				var optionIDs []string
				if item.Value(store.accounts.column.Name, &optionIDs) == nil && len(optionIDs) > 0 {
					optionID = optionIDs[0]
				}
			}
			values.Account, unknown = store.accounts.read(optionID)
		}
		rows = append(rows, Row{
			ID: item.ID,
			Values: Values{
				Name:     item.Text(columnName),
				Start:    date.Start,
				End:      date.End,
				TimeZone: date.TimeZone,
				Location: item.Text(columnLocation),
				Notes:    item.Text(columnNotes),
				Status:   item.Option(columnStatus),
				Repeats:  item.Checkbox(columnRepeats),
				Meet:     values.Meet,
				MeetLink: values.MeetLink,
				Account:  values.Account,
			},
			AccountUnknown: unknown,
			GoogleID:       item.Text(columnGoogleID),
			GoogleLink:     item.Text(columnLink),
			SyncCheck:      item.Text(columnCheck),
			UpdatedAt:      item.UpdatedAt,
			CreatedAt:      item.CreatedAt,
		})
	}
	return rows, nil
}

func (store *tableStore) cells(values *Values, googleID, link, check string) map[string]any {
	out := map[string]any{columnGoogleID: googleID, columnCheck: check}
	if link != "" {
		out[columnLink] = link
	}
	if values == nil {
		return out
	}
	when := map[string]any{"start": values.Start}
	if values.End != "" {
		when["end"] = values.End
	}
	if values.TimeZone != "" {
		when["timeZone"] = values.TimeZone
	}
	status := values.Status
	if status == "" {
		status = statusConfirmed
	}
	out[columnName] = values.Name
	out[columnWhen] = when
	out[columnLocation] = values.Location
	out[columnNotes] = values.Notes
	out[columnStatus] = status
	out[columnRepeats] = values.Repeats
	if store.accounts != nil && values.Account != "" {
		if name, ok := store.account(values.Account); ok {
			out[store.accounts.column.Name] = name
		}
	}
	if !store.meet {
		return out
	}
	out[store.meetColumn] = values.Meet
	if values.MeetLink != "" {
		out[store.linkColumn] = values.MeetLink
	} else {
		out[store.linkColumn] = nil // an empty link column is cleared, not set to ""
	}
	return out
}

func (store *tableStore) Add(values Values, googleID, link, check string) (string, error) {
	id, err := store.table.Add(store.cells(&values, googleID, link, check))
	if err == nil {
		store.wait(id, &values)
	}
	return id, err
}

// wait notes a row whose calendar's option isn't made yet.
func (store *tableStore) wait(rowID string, values *Values) {
	if store.accounts == nil || values == nil || values.Account == "" {
		return
	}
	if _, ok := store.account(values.Account); ok {
		return
	}
	if _, planned := store.accounts.planned[values.Account]; planned {
		store.waiting[rowID] = values.Account
	}
}

// Update waits for Flush, which writes up to a hundred rows a call.
func (store *tableStore) Update(rowID string, values *Values, googleID, link, check string) error {
	next := store.cells(values, googleID, link, check)
	store.wait(rowID, values)
	if current, ok := store.pending[rowID]; ok {
		for key, value := range next {
			current[key] = value
		}
		return nil
	}
	store.pending[rowID] = next
	store.order = append(store.order, rowID)
	return nil
}

func (store *tableStore) Trash(rowID string) error {
	delete(store.pending, rowID)
	delete(store.waiting, rowID)
	return store.table.Remove(rowID)
}

func (store *tableStore) Flush() error {
	store.makeOptions()
	batch := map[string]map[string]any{}
	for _, rowID := range store.order {
		values, ok := store.pending[rowID]
		if !ok {
			continue
		}
		batch[rowID] = values
		if len(batch) == 100 {
			if err := store.table.UpdateMany(batch); err != nil {
				return err
			}
			batch = map[string]map[string]any{}
		}
	}
	store.pending, store.order = map[string]map[string]any{}, nil
	if len(batch) == 0 {
		return nil
	}
	return store.table.UpdateMany(batch)
}

// makeOptions makes the Account options rows wait for: the first row of a
// calendar takes its new option with one call, and the rest then name it in
// the batch. A failure leaves those rows without an Account and is shown
// on the app's page; the sync goes on.
func (store *tableStore) makeOptions() {
	if len(store.waiting) == 0 {
		return
	}
	rows := make([]string, 0, len(store.waiting))
	for rowID := range store.waiting {
		rows = append(rows, rowID)
	}
	sort.Strings(rows)
	failed := map[string]bool{}
	for _, rowID := range rows {
		key := store.waiting[rowID]
		if failed[key] {
			continue
		}
		name, made := store.account(key)
		if !made {
			name = store.accounts.planned[key]
			if err := makeOption(store.table.Tenancy, store.accounts.column, rowID, key, name); err != nil {
				failed[key] = true
				store.accountProblem = "Could not add " + name + " to the Account column: " + err.Error()
				leafen.Log("account option: " + err.Error())
				continue
			}
			store.accounts.added(key, name)
			store.addOptionLocally(key, name)
		}
		if _, ok := store.pending[rowID]; !ok {
			store.pending[rowID] = map[string]any{}
			store.order = append(store.order, rowID)
		}
		store.pending[rowID][store.accounts.column.Name] = name
	}
	store.waiting = map[string]string{}
}

// addOptionLocally lets the SDK name an option made in this run.
func (store *tableStore) addOptionLocally(key, name string) {
	for index, column := range store.table.Columns {
		if column.ID != store.accounts.column.ID {
			continue
		}
		if column.Config == nil {
			column.Config = map[string]any{}
		}
		options, _ := column.Config["options"].([]any)
		column.Config["options"] = append(options, map[string]any{"id": accountOptionID + key, "name": name, "color": "default"})
		store.table.Columns[index] = column
	}
}

// Names people may give the Meet columns when they add them by hand,
// written as normalName writes them.
var (
	meetNames = []string{"add google meet", "add meet", "add meet link", "add google meet link", "google meet", "meet"}
	linkNames = []string{"meet link", "google meet link", "meet url", "google meet url", "meeting link"}
)

// normalName ignores capitals and extra spaces in a column's name.
func normalName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

// findMeetColumns finds the Meet checkbox and link columns, by the names
// the app gives them or names close to them. problem says, for the app
// page, why Meet links can't work when only part of it is set up.
func findMeetColumns(columns []leafen.Column) (meet, link, problem string) {
	var wrongMeet, wrongLink string
	for _, wanted := range meetNames {
		for _, column := range columns {
			if normalName(column.Name) != wanted {
				continue
			}
			if column.Type == "checkbox" {
				if meet == "" {
					meet = column.Name
				}
			} else if wrongMeet == "" {
				wrongMeet = column.Name
			}
		}
	}
	for _, wanted := range linkNames {
		for _, column := range columns {
			if normalName(column.Name) != wanted || column.Name == meet {
				continue
			}
			if column.Type == "url" || column.Type == "rich_text" {
				if link == "" {
					link = column.Name
				}
			} else if wrongLink == "" {
				wrongLink = column.Name
			}
		}
	}
	switch {
	case meet != "" && link != "":
		return meet, link, ""
	case wrongMeet != "" && meet == "":
		problem = "Google Meet links are off: the \"" + wrongMeet + "\" column must be a Checkbox."
	case wrongLink != "" && link == "":
		problem = "Google Meet links are off: the \"" + wrongLink + "\" column must be a URL."
	case meet != "":
		problem = "Google Meet links are off: add a URL property named \"Meet link\" to your calendar."
	case link != "":
		problem = "Google Meet links are off: add a Checkbox property named \"Add Google Meet\" to your calendar."
	}
	return "", "", problem
}
