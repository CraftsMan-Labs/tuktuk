"use strict";

const byId = (id) => document.getElementById(id);
const connection = byId("connection");
const title = byId("room-title");
const entry = byId("entry");
const invitation = byId("invitation");
const session = byId("session");
const mode = byId("mode");
const frames = byId("frames");
const empty = byId("empty");
const compose = byId("compose");
const message = byId("message");
const submission = byId("submission");
const submit = byId("send");
const playback = byId("playback");
const play = byId("play");
const previous = byId("previous");
const next = byId("next");
const position = byId("position");
let active;

function reset(status, focus = false) {
  if (active) {
    clearTimeout(active.pollTimer);
    clearTimeout(active.playTimer);
    active.token = "";
    active = undefined;
  }
  frames.replaceChildren();
  message.value = "";
  message.readOnly = false;
  submit.disabled = false;
  submit.textContent = "Send";
  submission.textContent = "";
  title.textContent = "Guest access";
  connection.textContent = status;
  compose.hidden = true;
  session.hidden = true;
  entry.hidden = false;
  if (focus) invitation.focus();
}

function join(token) {
  if (!/^tuk-invite-[0-9a-f]{64}$/.test(token)) {
    connection.textContent = "Enter the invitation code from the operator's link.";
    return;
  }
  reset("Connecting…");
  invitation.value = "";
  const state = { token, cursor: 0, revision: 0, replay: [], index: 0, latest: 0 };
  active = state;
  entry.hidden = true;
  poll(state);
}

function request(state, path, body) {
  const headers = { Authorization: "TukTuk-Invite " + state.token };
  if (body) headers["Content-Type"] = "application/json";
  return fetch(path, {
    method: body ? "POST" : "GET",
    headers,
    body: body ? JSON.stringify(body) : undefined,
    credentials: "omit",
    cache: "no-store",
    redirect: "error",
    signal: AbortSignal.timeout(8000),
  });
}

function frame(row) {
  const item = document.createElement("li");
  const stamp = document.createElement("p");
  stamp.className = "stamp";
  const source = row.kind === "excerpt" ? " · published excerpt" : "";
  stamp.textContent = `#${row.seq} · ${new Date(row.at).toLocaleTimeString()} · ${row.from}${source}`;
  const text = document.createElement("p");
  text.className = "frame-text";
  text.textContent = row.text;
  item.append(stamp, text);
  return item;
}

function showReplay(state) {
  const row = state.replay[state.index];
  if (row && frames.firstElementChild?.dataset.seq !== String(row.seq)) {
    const item = frame(row);
    item.dataset.seq = String(row.seq);
    frames.replaceChildren(item);
  }
  empty.hidden = Boolean(row);
  const info = row ? `${state.index + 1} / ${state.latest}` : "No frames";
  if (position.textContent !== info) position.textContent = info;
  previous.disabled = state.index === 0;
  next.disabled = state.index + 1 >= state.replay.length;
  play.disabled = !state.playTimer && state.replay.length < 2;
  play.textContent = state.playTimer ? "Pause" : "Play";
}

function pollLater(state, delay) {
  clearTimeout(state.pollTimer);
  state.pollTimer = setTimeout(() => poll(state), delay);
}

async function poll(state) {
  if (state !== active || state.polling) return;
  state.polling = true;
  let delay = 1000;
  try {
    const res = await request(state, `/collab/snapshot?after=${state.cursor}`);
    if (state !== active) return;
    if (res.status === 403 || res.status === 404) {
      reset("Invitation expired, revoked, or unavailable.", true);
      return;
    }
    if (!res.ok) throw new Error("snapshot unavailable");
    const data = await res.json();
    if (state !== active) return;
    const status = data.replay ? "Connected to read-only replay." : "Connected to live room.";
    if (connection.textContent !== status) connection.textContent = status;
    title.textContent = data.title;
    session.hidden = false;
    state.revision = data.revision;
    state.latest = data.latest;
    state.cursor = data.next;
    compose.hidden = data.role !== "controller";
    playback.hidden = !data.replay;
    if (data.replay) {
      mode.textContent = "REPLAY · VIEWER · NO ACTIONS WILL RUN";
      if (data.frames) state.replay.push(...data.frames);
      showReplay(state);
    } else {
      mode.textContent = `${data.role.toUpperCase()} · RECORDING ${data.recording ? "ON · NEW POSTS ARE SAVED" : "OFF"}`;
      if (data.frames) frames.append(...data.frames.map(frame));
      empty.hidden = data.latest > 0;
    }
    if (data.next < data.latest) delay = 0;
  } catch {
    if (state === active) connection.textContent = "Connection interrupted. Reconnecting…";
  } finally {
    state.polling = false;
    if (state === active) pollLater(state, delay);
  }
}

function pause(state) {
  clearTimeout(state.playTimer);
  state.playTimer = undefined;
}

function advanceReplay(state) {
  const current = state.replay[state.index];
  const following = state.replay[state.index + 1];
  if (following) {
    const delay = Math.max(160, Math.min(4000, Date.parse(following.at) - Date.parse(current.at)));
    state.playTimer = setTimeout(() => {
      state.index++;
      advanceReplay(state);
    }, delay);
  } else {
    pause(state);
  }
  showReplay(state);
}

function commandId() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
}

async function send(event) {
  event.preventDefault();
  const state = active;
  if (!state || state.sending || compose.hidden) return;
  if (!state.pending) {
    if (!message.value.trim() || new TextEncoder().encode(message.value).length > 2048) {
      submission.textContent = "Enter between 1 and 2,048 bytes of text.";
      return;
    }
    state.pending = { revision: state.revision, commandId: commandId(), text: message.value };
  }
  state.sending = true;
  submit.disabled = true;
  message.readOnly = true;
  try {
    const res = await request(state, "/collab/send", state.pending);
    if (state !== active) return;
    if (res.status === 403 || res.status === 404) {
      reset("Invitation expired, revoked, or unavailable.", true);
    } else if (res.ok) {
      state.pending = undefined;
      message.value = "";
      submission.textContent = "Message sent.";
      pollLater(state, 0);
    } else if (res.status === 409 || res.status === 400 || res.status === 413) {
      const detail = await res.text();
      if (state !== active) return;
      state.pending = undefined;
      submission.textContent = detail.trim();
      pollLater(state, 0);
    } else {
      throw new Error("send uncertain");
    }
  } catch {
    if (state === active) submission.textContent = "Delivery is uncertain. Retry sends the same request without duplicating the message.";
  } finally {
    if (state === active) {
      state.sending = false;
      message.readOnly = Boolean(state.pending);
      submit.disabled = false;
      submit.textContent = state.pending ? "Retry send" : "Send";
    }
  }
}

byId("join").addEventListener("submit", (event) => {
  event.preventDefault();
  join(invitation.value.trim());
});
byId("leave").addEventListener("click", () => reset("You left the shared session.", true));
compose.addEventListener("submit", send);
previous.addEventListener("click", () => {
  pause(active);
  active.index--;
  showReplay(active);
});
next.addEventListener("click", () => {
  pause(active);
  active.index++;
  showReplay(active);
});
play.addEventListener("click", () => {
  if (active.playTimer) {
    pause(active);
    showReplay(active);
  } else {
    if (active.index + 1 >= active.replay.length) active.index = 0;
    advanceReplay(active);
  }
});

if (location.hash) {
  const token = location.hash.slice(1);
  history.replaceState(null, "", "/collab");
  join(token);
}
