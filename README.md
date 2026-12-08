# Google Calendar Sync for Leafen

By Vincent Termini · [Apache-2.0](LICENSE)

This [Leafen](https://github.com/leafen-org/leafen) app keeps your Google calendars and a private Leafen calendar database in sync, both ways. One person can connect up to 5 Google accounts and sync up to 20 of their calendars into one Leafen calendar.

## What it does

- Each person gets a private "Google Calendar" database in Leafen, with a calendar view.
- Every 5 minutes, changes on either side show up on the other side. A "Sync now" button runs the sync right away.
- Each event's "Account" shows which calendar it is in, with the name and emoji you gave that calendar (for example "💼 Work").
- To get a Google Meet link, tick "Add Google Meet". The link shows up in "Meet link" within a sync or two.
- If one Google account needs you to sign in again, the others keep syncing.

## Good to know before you start

The app's page shows this same list, under "Good to know before you start".

### What Leafen changes in Google

- Changes you make in Leafen go to Google within 5 minutes. If both sides change the same event, the newer change wins.
- **Guests are not emailed** about changes made from Leafen. Their calendars update, but Google sends no message.
- **Setting Status to "Cancelled" deletes the event in Google.** If you organize the event, it is cancelled for every guest, without an email. If you are a guest, it only leaves your calendar.
- Putting an event in the Leafen trash never deletes it in Google. This protects real meetings from a slip in Leafen. An event deleted in Google goes to the Leafen trash.
- Google refuses some changes to meetings someone else organizes. The app skips those and says so on its page.

### Your calendars

- A new event with an empty Account goes to your first calendar. Pick an Account to put it somewhere else.
- Changing an event's Account moves it: the app makes a new event in the other calendar and deletes the old one. A moved event gets a new Meet link if it had one.
- **Events with guests are never moved**, because moving would cancel them for the guests. Their Account goes back, and you get a Leafen notice. Move those in Google Calendar.
- An event you are invited to that shows in two of your calendars is two events in Leafen, one for each calendar.
- A duplicated event (⌘D in Leafen) becomes a new event in Google, without the guests and with its own Meet link if "Add Google Meet" is ticked. Changing or cancelling the copy never touches the original.
- Removing a calendar on the app's page stops its sync. Its events stay in Leafen and in Google. Adding it again picks them up where they were.

### Repeating events

- Each meeting of a repeating event is its own event in Leafen, on its own day, with "Repeats" ticked. Meetings from 30 days back to 3 months ahead show; each day, the next day's meetings come in.
- Changing or cancelling one meeting in Leafen changes or cancels only that meeting in Google, like "This event" in Google Calendar. To change the whole series, change it in Google; every meeting in Leafen follows.
- You can't make a new repeating event from Leafen. Ticking "Repeats" on a new event does nothing; make repeating events in Google.

### Google Meet

- Events that already have a Meet in Google show their link too.
- Unticking "Add Google Meet" does not remove the meeting. The box ticks itself again, because the meeting still exists in Google. To remove a Meet, remove it in Google Calendar.

### What stays in Google only

- Birthdays, focus time, out of office, working location, and events Gmail adds (flights, bookings).
- Events that ended more than 30 days before a calendar was added. A big calendar takes a few runs to come in.

## Upgrading from an earlier version

Leafen doesn't add new columns to a calendar database that already exists. People who start using the app on the current version get every column on their own; people who used an earlier version add the missing ones once by hand ("Add a property" on any event). Capital letters and spaces in the names don't matter.

- **From before 0.2.0:** add "Add Google Meet" as a Checkbox and "Meet link" as a URL. If only one is found, or one has the wrong type, the app's page says what to fix. Until both are there, the sync works without Meet links. Events that had a Meet before show their link after they next change in Google.
- **From before 0.3.0:** add "Account" as a Select, with no options; the app adds one for each calendar. Until you add it, all your calendars still sync, but you can't see or pick an event's calendar, and new events go to your first calendar. Your existing calendar keeps syncing with nothing read again.
- **From before 0.4.0:** each repeating event was one row on the day its series started. The first syncs after the update replace those rows with one row for each meeting. **Notes you typed into those old rows are not kept**, so copy them out first. Nothing changes in Google.

## Setup for the Leafen admin

You do these steps one time for the whole server.

### 1. Make a Google OAuth client

1. Go to https://console.cloud.google.com and make a project, or pick one you have.
2. Open "APIs & Services", then "Library". Search for "Google Calendar API" and press "Enable".
3. Open "APIs & Services", then "OAuth consent screen". Fill in the app name and your email.
4. On the consent screen, add these two scopes:
   - `https://www.googleapis.com/auth/calendar.events`
   - `https://www.googleapis.com/auth/calendar.calendarlist.readonly`
5. If the app is in "Testing" mode, add each person who will use it as a test user. In "Testing", Google ends each sign-in after 7 days, and people must press "Connect Google" again each week. To avoid the 7-day limit, use one of these ([Google's rules](https://support.google.com/cloud/answer/15549945)):
   - **Internal** user type, if you have Google Workspace or Cloud Identity. Only people in your organization can sign in. Google shows no warning.
   - **Personal** user type, for a new app only. Only the Google account that made the app can sign in, so it fits one person with one Google account. You can't change this type later.
   - **External**, with "Publish app" pressed on the consent screen. Any Google account can sign in. Until Google verifies the app, people see an "unverified app" warning, and at most 100 new people can sign in over the app's whole life.
6. Open "Credentials", press "Create credentials", and pick "OAuth client ID".
7. Pick "Web application" as the type.
8. Leave this page open. You add the return address in step 3 below.

### 2. Install the app in Leafen

1. In Leafen, go to Settings, then Apps.
2. Upload `google-calendar-sync-0.4.3.leafenapp` from this repository's [Releases](https://github.com/noctjar/leafen-google-calendar-sync/releases), or build it yourself (see below).
3. Read the permission list and approve it.
4. Pick who may use the app: everyone, or chosen groups and people.

### 3. Connect the OAuth client

1. Open the app's secrets window in Leafen. It shows a return address.
2. Copy that return address into the Google OAuth client, under "Authorized redirect URIs". Press "Save" in Google.
3. In Leafen, set `GOOGLE_CLIENT_ID` to the client ID from Google.
4. In Leafen, set `GOOGLE_CLIENT_SECRET` to the client secret from Google.
5. The app has 5 Google sign-in slots, one for each Google account a person can connect. Set the same client ID and secret for the other four too: `GOOGLE2_CLIENT_ID` and `GOOGLE2_CLIENT_SECRET`, then `GOOGLE3_…`, `GOOGLE4_…` and `GOOGLE5_…`. All slots use the same return address, so you add it to Google only once. If you skip a slot, people can connect fewer accounts; the app says so when they try.

## Setup for each person

1. Open the Google Calendar Sync app in Leafen.
2. Press "Connect Google" and sign in.
3. Press "Add a calendar", pick the calendar, give it a name and any emoji (pick one, or paste your own), and press "Add and sync".
4. To add calendars from another Google account, press "Connect another Google account" and do step 3 for it.
5. Press "Open my calendar" to see your events in Leafen.

## Build from source

You need Go 1.24 or later and the `leafen` command:

```sh
leafen app validate .   # checks the app and builds the worker
leafen app build .      # makes google-calendar-sync-<version>.leafenapp
leafen app dev .        # runs it against a local Leafen server
```

Without `leafen`, build the worker by hand:

```sh
cd worker && GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -ldflags='-s -w' -buildmode=c-shared -o ../workers/main.wasm .
```

To run the tests:

```sh
cd worker && go test ./...
```

## License

Apache-2.0, see [LICENSE](LICENSE). `sdk-go/` and `ui/leafen-app-sdk.js` are copies of Leafen's app SDKs, also Apache-2.0 (see [NOTICE](NOTICE)).
