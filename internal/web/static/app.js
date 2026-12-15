"use strict";

// Live view pauses after this long without input, so the sensor can cool down.
const idleLimit = 10 * 60 * 1000;

const camera = document.getElementById("camera");
const live = document.getElementById("live");
// The page is paused while this note shows.
const paused = document.getElementById("paused");
const exposure = document.getElementById("exposure");
const exposureNote = document.getElementById("exposure-note");
const selects = exposure.querySelectorAll("select");
const nudges = exposure.querySelectorAll("button");

// The id of the stream that the picture shows.
let stream = "";
let lastInput = Date.now();
// Counts the changes sent. What the camera said before the newest one is out
// of date.
let changes = 0;
// What the camera has, from the last read and the changes since.
let settings;
// A change waits this long for the next one in its dropdown, so a held key or
// fast clicks send only the last value.
const sendDelay = 250;
// When each dropdown's change not sent yet is due.
const waiting = new Map();

async function readStatus() {
  const response = await fetch(`/api/status?stream=${stream}`);
  if (!response.ok) {
    throw new Error(`status ${response.status}`);
  }
  return response.json();
}

function describe({ connected, model, error }) {
  if (connected) {
    return error ? `${model}: ${error}` : model;
  }
  return error ? `No camera: ${error}. Still looking for it.` : "Looking for the camera";
}

function showLive() {
  stream = crypto.randomUUID();
  live.src = `/live.mjpg?id=${stream}`;
  live.hidden = false;
}

function hideLive() {
  live.hidden = true;
  live.removeAttribute("src");
}

function showSetting(select, { value, choices }) {
  // Bulb and the like are not among the choices. They show, but can't be chosen.
  const offered = choices.includes(value);
  const wanted = offered ? choices : [value, ...choices];
  const shown = Array.from(select.options, (option) => option.value);
  // An open dropdown is only touched when something has changed.
  if (wanted.join("\n") !== shown.join("\n")) {
    select.replaceChildren(...wanted.map((choice) => new Option(choice, choice)));
  }
  select.options[0].disabled = !offered;
  select.value = value;
  select.disabled = choices.length === 0;
}

// A button's value is how far it goes in its dropdown's list.
function showNudges() {
  for (const button of nudges) {
    const { options, selectedIndex } = document.getElementById(button.name);
    const to = options[selectedIndex + Number(button.value)];
    button.disabled = options[selectedIndex].disabled || !to || to.disabled;
  }
}

async function readSettings() {
  const sent = changes;
  const response = await fetch("/api/settings");
  const body = await response.json();
  // A busy camera says nothing about its settings. The controls stay as they are.
  if (sent !== changes || waiting.size > 0 || response.status === 503) {
    return;
  }
  exposure.hidden = false;
  if (!response.ok) {
    // What the camera has now is not known.
    for (const select of selects) {
      select.replaceChildren();
    }
    exposure.disabled = true;
    const note = `Can't set the exposure: ${body.error}`;
    // A screen reader reads the note out each time it is written.
    if (exposureNote.textContent !== note) {
      exposureNote.textContent = note;
    }
    return;
  }
  // The controls are disabled while the note says why they can't be read.
  if (exposure.disabled) {
    exposure.disabled = false;
    exposureNote.textContent = "";
  }
  settings = body;
  for (const select of selects) {
    showSetting(select, settings[select.id]);
  }
  showNudges();
}

function changeSetting(select) {
  exposureNote.textContent = "";
  showNudges();
  if (!waiting.has(select.id)) {
    setTimeout(() => sendLater(select), sendDelay);
  }
  waiting.set(select.id, Date.now() + sendDelay);
}

// sendLater sends the dropdown's value once it has stayed for sendDelay.
function sendLater(select) {
  const wait = waiting.get(select.id) - Date.now();
  if (wait > 0) {
    setTimeout(() => sendLater(select), wait);
    return;
  }
  waiting.delete(select.id);
  return sendSetting(select);
}

async function sendSetting(select) {
  changes++;
  const value = select.value;
  const response = await fetch("/api/settings", {
    method: "PUT",
    body: JSON.stringify({ setting: select.id, value }),
  });
  if (response.ok) {
    settings[select.id].value = value;
    return;
  }
  const { error } = await response.json();
  // A newer choice in the same dropdown gets its own answer.
  if (select.value !== value) {
    return;
  }
  exposureNote.textContent = `Not changed: ${error}`;
  // Without another read, as a busy camera wouldn't answer it.
  showSetting(select, settings[select.id]);
  showNudges();
}

async function update() {
  if (Date.now() - lastInput >= idleLimit) {
    paused.hidden = false;
  }
  try {
    const status = await readStatus();
    camera.textContent = describe(status.camera);
    if (!status.camera.connected || !paused.hidden) {
      hideLive();
    } else if (!status.streaming) {
      // The browser doesn't say when the server has ended the stream.
      showLive();
    }
    // A paused page leaves the camera alone. readSettings() shows the controls.
    if (status.camera.connected && paused.hidden) {
      await readSettings();
    } else {
      exposure.hidden = true;
    }
  } catch {
    camera.textContent = "coinbench is not running";
    hideLive();
    exposure.hidden = true;
  }
  setTimeout(update, 1000);
}

// The next update() starts it again.
live.addEventListener("error", hideLive);

function noteInput() {
  lastInput = Date.now();
}

exposure.addEventListener("change", (event) => {
  changeSetting(event.target);
});

for (const button of nudges) {
  button.addEventListener("click", () => {
    const select = document.getElementById(button.name);
    select.selectedIndex += Number(button.value);
    changeSetting(select);
  });
}

// Pointer events come from a mouse and from a touch screen. A screen reader
// can change a dropdown or press a button without either.
for (const type of ["pointerdown", "pointermove", "keydown", "wheel", "change", "click"]) {
  addEventListener(type, noteInput);
}

// Only the button ends a pause. If input did, a mouse crossing the window would.
document.getElementById("start").addEventListener("click", () => {
  paused.hidden = true;
});

update();
