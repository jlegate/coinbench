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
const frame = document.getElementById("frame");
const magnify = document.getElementById("magnify");
const levels = document.getElementById("levels");
const cantMagnify = document.getElementById("cant-magnify");
const magnifyHint = document.getElementById("magnify-hint");
const magnifyNote = document.getElementById("magnify-note");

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
// What live view shows and how far the camera magnifies, from the camera.
let view;
// Counts the views asked for. What the camera said before the newest is out of date.
let moves = 0;
// The place in the frame that was last asked for, and the part that the
// camera showed for it.
let middle = { x: 0.5, y: 0.5 };
let middlePart = { x: 0, y: 0, w: 1, h: 1 };
// Whether the page shows the picture at twice its size.
let enlarged = false;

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

// The picture shows again at its own size, not enlarged.
function hideLive() {
  live.hidden = true;
  live.removeAttribute("src");
  enlarged = false;
  live.style.transform = "";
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

function clamp(value, low, high) {
  return Math.min(Math.max(value, low), high);
}

// shownPart returns the part of the frame that the picture's box shows. An
// enlarged picture shows half of the camera's part each way, around the middle
// where the part allows it.
function shownPart() {
  const { part } = view;
  if (!enlarged) {
    return part;
  }
  const w = part.w / 2;
  const h = part.h / 2;
  return {
    x: clamp(middle.x - w / 2, part.x, part.x + w),
    y: clamp(middle.y - h / 2, part.y, part.y + h),
    w,
    h,
  };
}

// showView takes what the camera said.
function showView(said) {
  view = said;
  const { zoom, part, choices } = view;
  // The last level is the camera's highest, enlarged by the page.
  const highest = choices.at(-1);
  const wanted = highest > 1 ? [...choices, 2 * highest] : [];
  enlarged &&= zoom === highest && wanted.length > 0;
  // A magnified part that this page didn't get for its place: another page
  // has moved the view. The height goes with the width.
  if (zoom !== 1 && (part.x !== middlePart.x || part.y !== middlePart.y || part.w !== middlePart.w)) {
    middle = { x: part.x + part.w / 2, y: part.y + part.h / 2 };
    middlePart = part;
  }

  const made = Array.from(levels.children, (button) => Number(button.value));
  // A button keeps the focus unless the levels have changed.
  if (wanted.join() !== made.join()) {
    levels.replaceChildren(
      ...wanted.map((level) => {
        const button = document.createElement("button");
        button.type = "button";
        button.value = level;
        button.textContent = `${level}x`;
        button.setAttribute("aria-label", `${level} times`);
        return button;
      }),
    );
  }
  for (const button of levels.children) {
    button.setAttribute("aria-pressed", Number(button.value) === (enlarged ? 2 * zoom : zoom));
  }
  cantMagnify.hidden = wanted.length > 0;
  magnifyHint.hidden = wanted.length === 0;
  magnify.hidden = false;

  frame.classList.toggle("can-magnify", wanted.length > 0 && zoom === 1);
  frame.classList.toggle("magnified", zoom !== 1);
  const shown = shownPart();
  live.style.transform = enlarged ? "scale(2)" : "";
  // Twice as large around this point, the picture fills its box with the shown part.
  live.style.transformOrigin = `${((shown.x - part.x) / shown.w) * 100}% ${((shown.y - part.y) / shown.h) * 100}%`;
}

async function readView() {
  const asked = moves;
  const response = await fetch("/api/magnification");
  const body = await response.json();
  // A busy camera says nothing about its view. The page stays as it is.
  if (asked !== moves || !response.ok) {
    return;
  }
  showView(body);
}

// magnifyAt asks the camera for zoom with the place at in the middle.
async function magnifyAt(zoom, at, enlarge) {
  const asked = ++moves;
  magnifyNote.textContent = "";
  const response = await fetch("/api/magnification", {
    method: "PUT",
    body: JSON.stringify({ zoom, x: at.x, y: at.y }),
  });
  const body = await response.json();
  // A newer one gets its own answer.
  if (asked !== moves) {
    return;
  }
  // A read that the camera ran before this move is dropped too.
  moves++;
  if (!response.ok) {
    magnifyNote.textContent = `Not changed: ${body.error}`;
    return;
  }
  middle = at;
  middlePart = body.part;
  enlarged = enlarge;
  showView(body);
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
      await Promise.all([readSettings(), readView()]);
    } else {
      exposure.hidden = true;
      magnify.hidden = true;
    }
  } catch {
    camera.textContent = "coinbench is not running";
    hideLive();
    exposure.hidden = true;
    magnify.hidden = true;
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

levels.addEventListener("click", (event) => {
  if (event.target === levels) {
    return;
  }
  const level = Number(event.target.value);
  const enlarge = level > view.choices.at(-1);
  magnifyAt(enlarge ? level / 2 : level, middle, enlarge);
});

// A click puts that place in the middle, magnified.
frame.addEventListener("click", (event) => {
  // The second click of a double click would count from the new part.
  if (event.detail > 1) {
    return;
  }
  if (magnify.hidden || view.choices.length < 2) {
    return;
  }
  const box = frame.getBoundingClientRect();
  const shown = shownPart();
  const at = {
    x: clamp(shown.x + ((event.clientX - box.left) / box.width) * shown.w, 0, 1),
    y: clamp(shown.y + ((event.clientY - box.top) / box.height) * shown.h, 0, 1),
  };
  magnifyAt(view.zoom === 1 ? view.choices[1] : view.zoom, at, enlarged);
});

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
