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
const photoForm = document.getElementById("photo-form");
const photo = document.getElementById("photo");
const coinID = document.getElementById("coin-id");
const takeButton = document.getElementById("take-photo");
const slowNote = document.getElementById("slow-note");
const question = document.getElementById("question");
const questionText = document.getElementById("question-text");
const photoNote = document.getElementById("photo-note");
const anotherPhoto = "A photo is being taken";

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
// Whether the camera can't say its settings. The exposure controls are
// disabled then.
let unreadable = false;
// The answers to the changes on their way. Each says whether its change was
// refused.
const sending = new Set();
// Whether this page's capture is on its way.
let taking = false;
// The long job that the last status named, such as "capture", or "".
let running = "";
// Counts the answers to this page's captures. A status asked for before the
// newest says nothing about running.
let captures = 0;
// Whether the controls are disabled for a photo, and the control that had the
// focus when they were.
let busy = false;
let focused = null;
// The capture that the question asks about.
let asked;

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
    unreadable = true;
    showBusy();
    showSlow();
    const note = `Can't set the exposure: ${body.error}`;
    // A screen reader reads the note out each time it is written.
    if (exposureNote.textContent !== note) {
      exposureNote.textContent = note;
    }
    return;
  }
  // The controls are disabled while the note says why they can't be read.
  if (unreadable) {
    unreadable = false;
    showBusy();
    exposureNote.textContent = "";
  }
  settings = body;
  for (const select of selects) {
    showSetting(select, settings[select.id]);
  }
  showNudges();
  showSlow();
}

// showSlow writes the note beside the button while the shutter's dropdown
// shows a value that the server calls slow.
function showSlow() {
  const { value } = document.getElementById("shutter");
  const slow = settings?.shutter.slow?.includes(value);
  const note = slow ? `Slow shutter (${value}). A photo should not need one this slow: check the light. It is taken anyway.` : "";
  if (slowNote.textContent !== note) {
    slowNote.textContent = note;
  }
}

function changeSetting(select) {
  exposureNote.textContent = "";
  showNudges();
  showSlow();
  if (!waiting.has(select.id)) {
    setTimeout(() => sendLater(select), sendDelay);
  }
  waiting.set(select.id, Date.now() + sendDelay);
}

// sendLater sends the dropdown's value once it has stayed for sendDelay.
function sendLater(select) {
  // Sent already, before a photo.
  if (!waiting.has(select.id)) {
    return;
  }
  const wait = waiting.get(select.id) - Date.now();
  if (wait > 0) {
    setTimeout(() => sendLater(select), wait);
    return;
  }
  waiting.delete(select.id);
  return sendChange(select);
}

// sendChange sends the dropdown's value, and keeps the answer for a photo to
// wait for.
function sendChange(select) {
  const answer = sendSetting(select);
  sending.add(answer);
  const sent = () => sending.delete(answer);
  answer.then(sent, sent);
  return answer;
}

// sendSetting returns whether the camera refused the change. An answer that
// a newer choice in the same dropdown has overtaken counts as neither.
async function sendSetting(select) {
  changes++;
  const value = select.value;
  const response = await fetch("/api/settings", {
    method: "PUT",
    body: JSON.stringify({ setting: select.id, value }),
  });
  if (response.ok) {
    settings[select.id].value = value;
    return false;
  }
  const { error } = await response.json();
  // A newer choice in the same dropdown gets its own answer.
  if (select.value !== value) {
    return false;
  }
  exposureNote.textContent = `Not changed: ${error}`;
  // Without another read, as a busy camera wouldn't answer it.
  showSetting(select, settings[select.id]);
  showNudges();
  showSlow();
  return true;
}

// showBusy disables the controls that would ask the camera for something
// while a photo is taken, by this page or another.
function showBusy() {
  const now = taking || running !== "";
  // Disabling a control takes its focus away.
  if (now && !busy) {
    focused = document.activeElement === document.body ? null : document.activeElement;
  }
  const ended = busy && !now;
  busy = now;
  exposure.disabled = unreadable || busy;
  magnify.disabled = busy;
  takeButton.disabled = busy;
  // Another page's photo leaves the question, which waits for it.
  for (const button of question.querySelectorAll("button")) {
    button.disabled = busy;
  }
  frame.classList.toggle("busy", busy);
  if (ended) {
    giveFocusBack();
  }
}

// giveFocusBack puts the focus where it was before the photo, unless the user
// has put it elsewhere. A control that has gone hands it to the button.
function giveFocusBack() {
  const to = focused?.isConnected && focused.checkVisibility() ? focused : takeButton;
  if (focused && document.activeElement === document.body) {
    // Does nothing when the box has hidden.
    to.focus();
  }
  focused = null;
}

// A screen reader reads the note out each time it is written.
function showPhotoNote(note) {
  if (photoNote.textContent !== note) {
    photoNote.textContent = note;
  }
}

// setRunning takes the job that a status names.
function setRunning(job) {
  // A paused page's note stays as it is.
  if (job && !running && !taking && paused.hidden) {
    showPhotoNote(anotherPhoto);
  }
  if (!job && photoNote.textContent === anotherPhoto) {
    showPhotoNote("");
  }
  running = job;
  showBusy();
}

// takePhoto sends the changes that wait first, so the photo has what the
// controls show.
async function takePhoto(request) {
  taking = true;
  showBusy();
  question.hidden = true;
  showPhotoNote("Taking the photo");
  const { note, body, sent } = await capture(request);
  // What a status said was about this photo, unless the answer names another.
  // Without a capture sent it may be about another page's.
  if (sent) {
    captures++;
    running = body?.running ?? "";
  }
  taking = false;
  showBusy();
  showPhotoNote(note);
  if (body?.exists) {
    asked = request;
    questionText.textContent = `${body.exists} is already there.`;
    question.hidden = false;
    document.getElementById("keep").focus();
  }
}

// capture returns the note for what became of the photo, whether the capture
// was sent, and the server's answer if there is one.
async function capture(request) {
  for (const id of [...waiting.keys()]) {
    waiting.delete(id);
    sendChange(document.getElementById(id));
  }
  try {
    const refused = await Promise.all(sending);
    if (refused.includes(true)) {
      return { note: "Not taken: the exposure could not be changed" };
    }
  } catch {
    return { note: "Not taken: coinbench stopped answering" };
  }
  try {
    const response = await fetch("/api/captures", {
      method: "POST",
      body: JSON.stringify(request),
    });
    const body = await response.json();
    if (!response.ok) {
      return { note: body.exists ? "" : `Not saved: ${body.error}`, body, sent: true };
    }
    const saved = `Saved ${body.file} in ${body.folder}`;
    const af = ". The lens is on AF, so the camera may have refocused. Set it to MF.";
    return { note: body.af ? saved + af : saved, body, sent: true };
  } catch {
    return { note: "coinbench stopped answering. The photo may still have been saved.", sent: true };
  }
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
    const answered = captures;
    const status = await readStatus();
    if (answered === captures) {
      setRunning(status.running ?? "");
    }
    camera.textContent = describe(status.camera);
    if (!status.camera.connected || !paused.hidden) {
      hideLive();
    } else if (!status.streaming) {
      // The browser doesn't say when the server has ended the stream.
      showLive();
    }
    // A paused page leaves the camera alone. readSettings() shows the controls.
    const watched = status.camera.connected && paused.hidden;
    photo.hidden = !watched;
    if (!watched) {
      exposure.hidden = true;
      magnify.hidden = true;
    } else if (!busy) {
      // During a photo each read would wait for the camera, and fail.
      await Promise.all([readSettings(), readView()]);
    }
  } catch {
    camera.textContent = "coinbench is not running";
    hideLive();
    exposure.hidden = true;
    magnify.hidden = true;
    photo.hidden = true;
    setRunning("");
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
  if (magnify.hidden || magnify.disabled || view.choices.length < 2) {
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

// Enter in the id field submits the form too.
photoForm.addEventListener("submit", (event) => {
  event.preventDefault();
  takePhoto({ id: coinID.value, side: photoForm.elements.side.value });
});

// The question is about the id and the side that it names.
photoForm.addEventListener("input", () => {
  question.hidden = true;
});

document.getElementById("replace").addEventListener("click", () => {
  takePhoto({ ...asked, replace: true });
});

document.getElementById("keep").addEventListener("click", () => {
  question.hidden = true;
  takeButton.focus();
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
