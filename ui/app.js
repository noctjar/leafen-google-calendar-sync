// Google Calendar Sync's screens: the app's page (Google accounts, the
// calendars to sync, status) and the side panel beside any page (status and
// Sync now).
import { connect } from "./leafen-app-sdk.js";

const app = await connect();
const place = document.body.dataset.place;
const root = document.getElementById("app");
document.documentElement.dataset.theme = app.context.theme;
app.onTheme((theme) => { document.documentElement.dataset.theme = theme; });

// The Google sign-in slots the manifest declares, in order.
const LOGINS = ["google", "google2", "google3", "google4", "google5"];
const MAX_CALENDARS = 20;
// Quick picks; the emoji box takes any emoji.
const EMOJIS = ["📅", "💼", "🏠", "👥", "🧾", "🎓", "⚽", "❤️", "✈️", "⭐"];

// firstEmoji is the first emoji in what was typed or pasted, kept whole
// (flags, skin tones and joined emoji such as 👩‍💻 are one), or "".
function firstEmoji(text) {
  const segments = typeof Intl.Segmenter === "function"
    ? [...new Intl.Segmenter(undefined, { granularity: "grapheme" }).segment(text)].map((part) => part.segment)
    : [...text];
  return segments.find((part) => /\p{Extended_Pictographic}|\p{Regional_Indicator}|\u20E3/u.test(part)) ?? "";
}

const view = {
  connected: [], // login slots with a Google sign-in
  emails: {}, // login → the account's address (its main calendar's ID)
  settings: null,
  status: null,
  picking: null, // { login, calendars, calendarId, name, emoji } while adding a calendar
  removing: "", // the calendar key whose Remove was pressed once
  busy: false,
  message: "",
  problem: "",
};

function h(tag, attributes = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(attributes)) {
    if (key === "on") for (const [event, handler] of Object.entries(value)) node.addEventListener(event, handler);
    else if (key === "value") node.value = value;
    else if (value !== undefined && value !== null && value !== false) node.setAttribute(key, value === true ? "" : String(value));
  }
  node.append(...children.flat(Infinity).filter((child) => child !== null && child !== undefined && child !== false));
  return node;
}

const zone = () => Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

function problemText(error) {
  if (error?.code === "LEAFEN_APP_OAUTH_NOT_READY") return "Your Leafen admin must add the Google client ID and secret for this sign-in in the app's settings first.";
  if (error?.code === "LEAFEN_APP_OAUTH_FAILED") return "Google sign-in did not finish. Try again.";
  if (error?.code === "LEAFEN_APP_STOPPED") return "An admin has stopped this app.";
  return error?.message || "Something went wrong. Try again.";
}

function ago(iso) {
  if (!iso) return "never";
  const minutes = Math.round((Date.now() - Date.parse(iso)) / 60000);
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes} min ago`;
  const hours = Math.round(minutes / 60);
  if (hours < 24) return `${hours} h ago`;
  return new Date(iso).toLocaleString();
}

const calendarsOf = (login) => app.action("calendars", { login }).then((answer) => answer.output.calendars ?? []);
const loginLabel = (login) => view.emails[login] || `Google account ${LOGINS.indexOf(login) + 1}`;
// The calendars as the worker reads them (an old single-calendar setup included).
const entries = () => view.status?.calendars ?? [];

async function load() {
  const [accounts, settings, status] = await Promise.all([
    app.connectedAccounts().catch(() => ({ accounts: [] })),
    app.storage.get("settings").catch(() => null),
    app.action("status").then((answer) => answer.output).catch(() => null),
  ]);
  view.connected = LOGINS.filter((login) => (accounts?.accounts ?? []).some((account) => account.key === login && account.connected));
  view.settings = settings;
  view.status = status;
  if (place !== "page") return;
  // Name each sign-in by its Google address.
  await Promise.all(view.connected.filter((login) => !view.emails[login]).map(async (login) => {
    const list = await calendarsOf(login).catch(() => []);
    const main = list.find((calendar) => calendar.primary);
    if (main) view.emails[login] = main.id;
  }));
}

async function busy(work) {
  view.busy = true;
  view.problem = "";
  view.message = "";
  render();
  try {
    await work();
  } catch (error) {
    view.problem = problemText(error);
  }
  view.busy = false;
  await load().catch(() => {});
  render();
}

// saveCalendars keeps the list the worker syncs, in order.
async function saveCalendars(list) {
  const settings = { ...(view.settings ?? {}), timeZone: zone() };
  delete settings.calendarId; // the single calendar of earlier versions, now in the list
  settings.calendars = list.map(({ login, calendarId, name }) => ({ login, calendarId, name }));
  await app.storage.set("settings", settings);
  view.settings = settings;
}

const connectGoogle = (login) => busy(async () => {
  await app.connectAccount(login);
  view.message = "Connected. Now add a calendar from it.";
});

const disconnectGoogle = (login) => busy(async () => {
  await app.disconnectAccount(login);
  delete view.emails[login];
  view.message = "Disconnected. Its calendars stop syncing until you connect it again.";
});

const startPicking = (login) => busy(async () => {
  const list = await calendarsOf(login);
  const taken = new Set(entries().filter((entry) => entry.login === login).map((entry) => entry.calendarId));
  // An old setup names the main calendar "primary".
  const available = list.filter((calendar) => !taken.has(calendar.id) && !(calendar.primary && taken.has("primary")));
  const first = available[0];
  const emoji = EMOJIS[entries().length % EMOJIS.length];
  view.picking = { login, calendars: available, calendarId: first?.id ?? "", name: first ? first.summary : "", emoji };
});

const addCalendar = () => busy(async () => {
  const picking = view.picking;
  const name = `${picking.emoji} ${picking.name.trim() || "Google"}`.trim().replaceAll(",", " ");
  await saveCalendars([...entries(), { login: picking.login, calendarId: picking.calendarId, name }]);
  view.picking = null;
  const { output } = await app.action("syncNow");
  view.status = output;
  view.message = output.importing ? `Added ${name}. Its events come in over the next few runs.` : `Added ${name}.`;
});

const removeCalendar = (key) => {
  if (view.removing !== key) {
    view.removing = key;
    render();
    return;
  }
  return busy(async () => {
    view.removing = "";
    await saveCalendars(entries().filter((entry) => entry.key !== key));
    view.message = "Removed. Its events stay in Leafen and in Google, but no longer sync.";
  });
};

const makeFirst = (key) => busy(async () => {
  const list = entries();
  const chosen = list.find((entry) => entry.key === key);
  await saveCalendars([chosen, ...list.filter((entry) => entry.key !== key)]);
  view.message = `New events without an Account now go to ${chosen.name}.`;
});

const syncNow = () => busy(async () => {
  const { output } = await app.action("syncNow");
  view.status = output;
  view.message = output.importing ? "Still bringing in events. The next runs finish it." : "Synced.";
});

const setPaused = (paused) => busy(async () => {
  await app.storage.set("settings", { ...(view.settings ?? {}), paused, timeZone: zone() });
});

async function openDatabase() {
  try {
    const { body } = await app.api("GET", "/app-data");
    const item = (body?.items ?? []).find((entry) => entry.key === "events" && entry.pageId);
    if (item) await app.openPage(item.pageId);
    else view.problem = "Your calendar database is not ready yet. Reload this page and try again.";
  } catch (error) {
    view.problem = problemText(error);
  }
  render();
}

function accountsCard() {
  const free = LOGINS.find((login) => !view.connected.includes(login));
  return h("div", { class: "card" },
    h("h2", {}, "Google accounts"),
    view.connected.length === 0
      ? h("p", { class: "muted" }, "Connect a Google account to start. Leafen keeps your Google sign-in. This app never sees your password.")
      : h("ul", { class: "list" }, view.connected.map((login) => h("li", {},
        h("span", { class: "grow" }, loginLabel(login)),
        h("button", { disabled: view.busy || entries().length >= MAX_CALENDARS, on: { click: () => startPicking(login) } }, "Add a calendar"),
        h("button", { disabled: view.busy, on: { click: () => disconnectGoogle(login) } }, "Disconnect")))),
    free
      ? h("button", { class: view.connected.length ? "" : "primary", disabled: view.busy, on: { click: () => connectGoogle(free) } },
        view.connected.length ? "Connect another Google account" : "Connect Google")
      : h("p", { class: "muted" }, `You have connected the most Google accounts this app takes (${LOGINS.length}).`));
}

function pickerCard() {
  const picking = view.picking;
  if (!picking) return null;
  const cancel = h("button", { disabled: view.busy, on: { click: () => { view.picking = null; render(); } } }, "Cancel");
  if (picking.calendars.length === 0) {
    return h("div", { class: "card" }, h("h2", {}, `Add a calendar from ${loginLabel(picking.login)}`),
      h("p", { class: "muted" }, "Every calendar you can edit in this account is already syncing."), cancel);
  }
  const select = h("select", { "aria-label": "Google calendar", on: { change: (event) => {
    picking.calendarId = event.target.value;
    picking.name = picking.calendars.find((calendar) => calendar.id === picking.calendarId)?.summary ?? "";
    render();
  } } }, picking.calendars.map((calendar) => h("option", { value: calendar.id, selected: calendar.id === picking.calendarId },
    calendar.summary + (calendar.primary ? " (main)" : ""))));
  const preview = h("span", { class: "preview", "aria-hidden": "true" }, picking.emoji);
  const hint = h("span", { class: "muted small" }, "");
  // Any emoji: typed, pasted, or from the computer's emoji picker
  // (Windows key + . on Windows, Control + Command + Space on a Mac).
  const own = h("input", { type: "text", class: "emoji-box", value: picking.emoji, "aria-label": "Any emoji", maxlength: "32",
    on: {
      input: (event) => {
        const emoji = firstEmoji(event.target.value);
        if (emoji) picking.emoji = emoji;
        preview.textContent = picking.emoji;
        hint.textContent = emoji || !event.target.value ? "" : "That isn't an emoji. Paste or pick one.";
      },
      blur: (event) => { event.target.value = picking.emoji; },
    } });
  const emojis = h("div", { class: "emojis" },
    h("div", { class: "row", role: "radiogroup", "aria-label": "Quick emoji" }, EMOJIS.map((emoji) =>
      h("button", { class: emoji === picking.emoji ? "emoji on" : "emoji", role: "radio", "aria-checked": String(emoji === picking.emoji),
        on: { click: () => { picking.emoji = emoji; render(); } } }, emoji))),
    h("label", { class: "row own" }, "Or any emoji:", own, hint),
    h("p", { class: "muted small" }, "On Windows press the Windows key and . (period); on a Mac press Control + Command + Space."));
  const name = h("input", { type: "text", value: picking.name, "aria-label": "Name", maxlength: "40",
    on: { input: (event) => { picking.name = event.target.value; } } });
  return h("div", { class: "card" },
    h("h2", {}, `Add a calendar from ${loginLabel(picking.login)}`),
    h("p", { class: "field" }, h("label", {}, "Calendar"), select),
    h("p", { class: "field" }, h("label", {}, "Name in Leafen"), h("span", { class: "row" }, preview, name)),
    emojis,
    h("p", { class: "muted" }, "The name and emoji show on each event, in its Account."),
    h("div", { class: "row" },
      h("button", { class: "primary", disabled: view.busy || !picking.calendarId, on: { click: addCalendar } }, "Add and sync"), cancel));
}

function calendarsCard() {
  const list = entries();
  if (list.length === 0) return null;
  return h("div", { class: "card" },
    h("h2", {}, "Calendars that sync"),
    h("ul", { class: "list" }, list.map((entry, index) => h("li", {},
      h("span", { class: "grow" },
        h("b", {}, entry.name), index === 0 ? h("span", { class: "tag" }, "first") : null,
        h("br"),
        h("span", { class: "muted" }, `${entry.calendarId === "primary" ? "Main calendar" : entry.calendarId} · ${loginLabel(entry.login)}`),
        !view.connected.includes(entry.login) ? h("span", { class: "error block" }, "This Google account is not connected.") : null,
        entry.lastError ? h("span", { class: "error block" }, entry.lastError) : null,
        entry.importing && view.status?.lastRun ? h("span", { class: "muted block" }, "Still bringing in its events.") : null),
      index > 0 ? h("button", { disabled: view.busy, on: { click: () => makeFirst(entry.key) } }, "Make first") : null,
      h("button", { disabled: view.busy, on: { click: () => removeCalendar(entry.key) } },
        view.removing === entry.key ? "Click again to remove" : "Remove")))),
    h("p", { class: "muted" }, "New events without an Account go to the first calendar. To move an event, change its Account."));
}

function statusCard() {
  const status = view.status;
  if (!entries().length) return null;
  const stats = status?.lastStats ?? {};
  const paused = Boolean(view.settings?.paused);
  return h("div", { class: "card" },
    h("h2", {}, paused ? "Sync is paused" : "Sync is on"),
    h("p", { class: "muted" }, `Last sync: ${ago(status?.lastRun)}. It runs every 5 minutes.`),
    h("p", { class: "muted" }, status?.lastScheduledRun ? `Last automatic sync: ${ago(status.lastScheduledRun)}.` : "No automatic sync has run yet."),
    status?.importing ? h("p", {}, "Still bringing in your events. Each run adds more.") : null,
    status?.lastError ? h("p", { class: "error" }, status.lastError) : null,
    h("div", { class: "stats" },
      h("div", { class: "stat" }, h("b", {}, String(stats.fromGoogle ?? 0)), "from Google"),
      h("div", { class: "stat" }, h("b", {}, String(stats.toGoogle ?? 0)), "to Google"),
      h("div", { class: "stat" }, h("b", {}, String((stats.deleted ?? 0) + (stats.trashed ?? 0))), "removed")),
    h("div", { class: "row" },
      h("button", { class: "primary", disabled: view.busy || view.connected.length === 0, on: { click: syncNow } }, view.busy ? "Syncing…" : "Sync now"),
      h("button", { disabled: view.busy, on: { click: openDatabase } }, "Open my calendar"),
      place === "page" ? h("button", { disabled: view.busy, on: { click: () => setPaused(!paused) } }, paused ? "Resume" : "Pause") : null));
}

// The caveats people should know before they use the sync. Open by default
// until the person has a calendar syncing; one click away after that.
const GOOD_TO_KNOW = [
  ["What Leafen changes in Google", [
    "Changes you make in Leafen go to Google within 5 minutes. If both sides change the same event, the newer change wins.",
    "Guests are not emailed about changes made from Leafen. Their calendars update, but Google sends no message.",
    "Setting Status to Cancelled deletes the event in Google. If you organize the event, it is cancelled for every guest, without an email. If you are a guest, it only leaves your calendar.",
    "Putting an event in the Leafen trash never deletes it in Google.",
    "Some changes to meetings someone else organizes are refused by Google. The app skips those and says so on this page.",
  ]],
  ["Your calendars", [
    "Each event's Account shows which calendar it is in. Leave it empty for your first calendar.",
    "Changing an event's Account moves it: a new event is made in the other calendar and the old one is deleted. A moved event gets a new Meet link.",
    "Events with guests are never moved, because moving would cancel them for the guests. Their Account goes back, and you get a notice. Move those in Google Calendar.",
    "An event you are invited to that shows in two of your calendars is two events in Leafen.",
    "Removing a calendar here stops its sync. Its events stay in Leafen and in Google.",
    "A duplicated event is a new event in Google, without the guests. The original stays as it is.",
  ]],
  ["Repeating events", [
    "Each meeting of a repeating event is its own event, from 30 days back to 3 months ahead. The next days' meetings come in each day.",
    "Changing or cancelling one meeting in Leafen changes only that meeting, like \"This event\" in Google. Change the whole series in Google.",
    "You can't make a new repeating event from Leafen. Make it in Google.",
  ]],
  ["Google Meet", [
    "Tick \"Add Google Meet\" and the link comes back in \"Meet link\" within a sync or two.",
    "Unticking the box does not remove the meeting from Google. Remove a Meet in Google Calendar.",
  ]],
  ["What stays in Google only", [
    "Birthdays, focus time, out of office, working location, and events Gmail adds (flights, bookings).",
    "Events that ended more than 30 days before a calendar was added.",
  ]],
];

function goodToKnowCard() {
  const open = entries().length === 0;
  return h("details", { class: "card", open },
    h("summary", {}, h("h2", { class: "inline" }, "Good to know before you start")),
    GOOD_TO_KNOW.map(([title, items]) => [h("h3", {}, title), h("ul", { class: "rules" }, items.map((item) => h("li", {}, item)))]));
}

const show = (...nodes) => root.replaceChildren(...nodes.flat().filter(Boolean));

function render() {
  const notes = [
    view.problem ? h("p", { class: "error", role: "alert" }, view.problem) : null,
    view.message ? h("p", { class: "ok", role: "status" }, view.message) : null,
  ];
  if (place === "panel") {
    show(h("h2", {}, "Google Calendar Sync"), notes,
      entries().length && view.connected.length ? statusCard()
        : h("p", { class: "muted" }, "Open the Google Calendar Sync app to set it up."));
    return;
  }
  show(
    h("h1", {}, "Google Calendar Sync"),
    h("p", { class: "muted" }, "Your Google calendars and a private Leafen calendar, kept in step both ways."),
    notes, entries().length === 0 ? goodToKnowCard() : null, accountsCard(), pickerCard(), calendarsCard(), statusCard(),
    entries().length ? goodToKnowCard() : null);
}

await load().catch((error) => { view.problem = problemText(error); });
render();
