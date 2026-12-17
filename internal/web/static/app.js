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
const regionOutline = document.getElementById("region");
const magnify = document.getElementById("magnify");
const levels = document.getElementById("levels");
const cantMagnify = document.getElementById("cant-magnify");
const magnifyHint = document.getElementById("magnify-hint");
const magnifyNote = document.getElementById("magnify-note");
const profileBox = document.getElementById("profiles");
const photoForm = document.getElementById("photo-form");
const photo = document.getElementById("photo");
const coinID = document.getElementById("coin-id");
const profile = document.getElementById("profile");
const profileNote = document.getElementById("profile-note");
const deleteButton = document.getElementById("delete-profile");
const deleteQuestion = document.getElementById("delete-question");
const keepProfile = document.getElementById("keep-profile");
const regionText = document.getElementById("region-text");
const newName = document.getElementById("new-name");
const createButton = document.getElementById("create");
const takeButton = document.getElementById("take-photo");
const slowNote = document.getElementById("slow-note");
const differsNote = document.getElementById("differs-note");
const setButton = document.getElementById("set-profile");
const question = document.getElementById("question");
const questionText = document.getElementById("question-text");
const photoNote = document.getElementById("photo-note");
const savedForm = document.getElementById("saved-form");
const savedBox = document.getElementById("saved");
const savedPhoto = document.getElementById("saved-photo");
const savedLine = document.getElementById("saved-line");
const jpegProfile = document.getElementById("jpeg-profile");
const fromRecord = jpegProfile.options[1];
const jpegLevel = document.getElementById("jpeg-level");
const makeButton = document.getElementById("make-jpeg");
const jpegQuestion = document.getElementById("jpeg-question");
const jpegKeep = document.getElementById("jpeg-keep");
const savedNote = document.getElementById("saved-note");
// Joins names as the server does.
const nameList = new Intl.ListFormat("en-GB");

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
// Whether this page's JPEG is on its way.
let making = false;
// The long job that the last status named, such as "capture", or "".
let running = "";
// Counts the answers to this page's captures and JPEGs. A status asked for
// before the newest says nothing about running.
let captures = 0;
// Whether the controls are disabled for a photo or a JPEG, the control that
// had the focus when they were, and the one that gets it if that has gone.
let busy = false;
let focused = null;
let fallback = takeButton;
// The capture that the question asks about.
let asked;
// What the last list said about each profile, by its name.
let profiles = new Map();
// Whether the dropdown has the names from the first list.
let listed = false;
// Why the last list could not be read, or "".
let unlisted = "";
const cantList = "The profiles can't be read: ";
// Whether a new profile is on its way.
let creating = false;
// The folder and the saved photos from the last list, by file name.
let savedFolder = "";
let savedPhotos = new Map();
// The saved profile last chosen for a JPEG, kept for the next photo without a record.
let kept = "";
// The JPEG that the question asks about.
let askedJPEG;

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
    showDiffers();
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
  showDiffers();
}

// showSlow writes the note below the button while the shutter's dropdown
// shows a value that the server calls slow.
function showSlow() {
  const { value } = document.getElementById("shutter");
  const slow = settings?.shutter.slow?.includes(value);
  const note = slow ? `Slow shutter (${value}). A photo should not need one this slow: check the light. It is taken anyway.` : "";
  if (slowNote.textContent !== note) {
    slowNote.textContent = note;
  }
}

// differences returns a list of the exposure dropdowns that show another value
// than the chosen profile's. A setting that the profile doesn't have is never in
// it, and neither is an empty dropdown.
function differences() {
  const chosen = profiles.get(profile.value);
  return Array.from(selects)
    .filter((select) => select.value && chosen?.[select.id] && chosen[select.id] !== select.value)
    .map((select) => {
      const wanted = chosen[select.id];
      const offered = Array.from(select.options).some((option) => option.value === wanted && !option.disabled);
      return { select, wanted, offered };
    });
}

// showDiffers says below the button which exposure dropdowns differ from the
// chosen profile, and shows the button that sets them.
function showDiffers() {
  const differs = differences();
  const note = differs
    .map(({ select, wanted, offered }) => {
      const sentence = `${select.labels[0].textContent} is ${select.value}, but ${profile.value} uses ${wanted}.`;
      return offered ? sentence : `${sentence} The camera does not offer ${wanted}.`;
    })
    .join(" ");
  if (differsNote.textContent !== note) {
    differsNote.textContent = note;
  }
  const hide = !differs.some(({ offered }) => offered);
  if (hide && document.activeElement === setButton) {
    takeButton.focus();
  }
  setButton.hidden = hide;
}

// setProfile puts the chosen profile's values in the exposure dropdowns, as if
// the user had chosen them there.
function setProfile() {
  // The camera would only say that it is busy.
  if (busy) {
    return;
  }
  const differs = differences().filter(({ offered }) => offered);
  // All of them first, as changeSetting() also says what still differs.
  for (const { select, wanted } of differs) {
    select.value = wanted;
  }
  for (const { select } of differs) {
    changeSetting(select);
  }
}

function changeSetting(select) {
  exposureNote.textContent = "";
  showNudges();
  showSlow();
  showDiffers();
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

// sendChanges sends the changes that wait, and waits for all that are on their
// way. It returns why the camera doesn't have what the controls show, or "".
async function sendChanges() {
  for (const id of [...waiting.keys()]) {
    waiting.delete(id);
    sendChange(document.getElementById(id));
  }
  try {
    const refused = await Promise.all(sending);
    return refused.includes(true) ? "the exposure could not be changed" : "";
  } catch {
    return "coinbench stopped answering";
  }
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
  showDiffers();
  return true;
}

// showBusy disables the controls that would ask the camera for something
// while a photo is taken or a JPEG made, by this page or another, and those
// that would start another job.
function showBusy() {
  const now = taking || making || running !== "";
  // Disabling a control takes its focus away.
  if (now && !busy) {
    focused = document.activeElement === document.body ? null : document.activeElement;
    fallback = making ? makeButton : takeButton;
  }
  const ended = busy && !now;
  busy = now;
  exposure.disabled = unreadable || busy;
  // Not the whole box: the sharpness line's controls ask the camera nothing.
  levels.disabled = busy;
  takeButton.disabled = busy;
  setButton.disabled = busy;
  createButton.disabled = busy;
  // Another page's photo leaves the question, which waits for it.
  for (const button of question.querySelectorAll("button")) {
    button.disabled = busy;
  }
  makeButton.disabled = busy || savedPhotos.size === 0;
  for (const button of jpegQuestion.querySelectorAll("button")) {
    button.disabled = busy;
  }
  frame.classList.toggle("busy", busy);
  if (ended) {
    // The first frame after a photo can be of the whole view.
    settleUntil = Date.now() + sharpnessSettle;
    giveFocusBack();
  }
}

// giveFocusBack puts the focus where it was before the job, unless the user
// has put it elsewhere. A control that has gone hands it to the job's button.
function giveFocusBack() {
  const to = focused?.isConnected && focused.checkVisibility() ? focused : fallback;
  if (focused && document.activeElement === document.body) {
    // Does nothing when the box has hidden.
    to.focus();
  }
  focused = null;
}

// showNote shows each text on a line of its own in the note. A screen reader
// reads the note out each time it is written.
function showNote(note, ...lines) {
  const shown = Array.from(note.children, (line) => line.textContent);
  if (lines.join("\n") === shown.join("\n")) {
    return;
  }
  note.replaceChildren(
    ...lines.map((text) => {
      const line = document.createElement("span");
      line.textContent = text;
      line.classList.toggle("warning", text.startsWith("Warning: "));
      return line;
    }),
  );
}

// anotherJob says what another page's job is doing.
function anotherJob(job) {
  return job === "jpeg" ? "A JPEG is being made" : "A photo is being taken";
}

// setRunning takes the job that a status names.
function setRunning(job) {
  // A paused page's note stays as it is.
  if (job && job !== running && !taking && !making && paused.hidden) {
    showNote(photoNote, anotherJob(job));
  }
  // Either job's text, as a page that paused during one job keeps its text
  // through the next.
  if (!job && ["jpeg", "capture"].map(anotherJob).includes(photoNote.textContent)) {
    showNote(photoNote);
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
  showNote(photoNote, "Taking the photo");
  const { lines, body, sent } = await capture(request);
  // What a status said was about this photo, unless the answer names another.
  // Without a capture sent it may be about another page's.
  if (sent) {
    captures++;
    running = body?.running ?? "";
  }
  // Before the controls come back, so the next press finds the photo listed.
  if (body?.file) {
    await readSavedPhotos();
  }
  taking = false;
  showBusy();
  showNote(photoNote, ...lines);
  if (body?.exists) {
    asked = request;
    const jpeg = request.profile ? `a JPEG with the profile ${request.profile}` : "a plain JPEG";
    questionText.textContent = `${body.exists} is already there. Replace it with a new photo and ${jpeg}?`;
    question.hidden = false;
    document.getElementById("keep").focus();
  }
}

// capture returns the note's lines for what became of the photo, whether the capture
// was sent, and the server's answer if there is one.
async function capture(request) {
  const problem = await sendChanges();
  if (problem) {
    return { lines: [`Not taken: ${problem}`] };
  }
  try {
    const response = await fetch("/api/captures", {
      method: "POST",
      body: JSON.stringify(request),
    });
    const body = await response.json();
    if (!response.ok) {
      return { lines: body.exists ? [] : [`Not saved: ${body.error}`], body, sent: true };
    }
    return { lines: savedLines(body), body, sent: true };
  } catch {
    return { lines: ["coinbench stopped answering. The photo may still have been saved."], sent: true };
  }
}

// savedLines returns the note's lines for a photo that was saved, with or
// without a JPEG.
function savedLines({ file, jpeg, folder, af, exposureError, large, clipped, jpegError, recordError, whiteBalance, profile, differs = [] }) {
  const lines = [`Saved ${jpeg ? `${file} and ${jpeg}` : file} in ${folder}`];
  for (const { setting, camera: had, profile: wanted } of differs) {
    lines.push(`Taken with ${setting === "iso" ? "ISO" : setting} ${had}, but ${profile} uses ${wanted}.`);
  }
  if (af) {
    lines.push("Warning: the lens is on AF, so the camera may have refocused. Set it to MF.");
  }
  if (exposureError !== undefined) {
    lines.push(exposureLine(profile, exposureError));
  }
  if (large) {
    // With another setting the reason is on a line above.
    lines.push(differs.length > 0 ? "Warning: that is a lot." : "Warning: that is a lot. The light or the camera may have moved.");
  }
  if (clipped) {
    lines.push("Warning: no JPEG. The sampling region is clipped, so the photo is too bright to correct.");
  } else if (jpegError) {
    lines.push(`No JPEG: ${jpegError}`);
  }
  if (whiteBalance === "none") {
    lines.push("Warning: the camera's white balance could not be read, so the colors are the sensor's.");
  }
  if (recordError) {
    lines.push(`No photo record: ${recordError}`);
  }
  return lines;
}

// stops is over 0 when the photo is too dark.
function exposureLine(profile, stops) {
  const background = `With the profile ${profile} the background was`;
  const off = Math.abs(stops).toFixed(2);
  if (off === "0.00") {
    return `${background} on target`;
  }
  return `${background} ${off} ${off > 1 ? "stops" : "stop"} too ${stops > 0 ? "dark" : "bright"}`;
}

// readSavedPhotos lists the saved photos in the dropdown. The chosen photo and
// profile stay chosen while they can be.
async function readSavedPhotos() {
  let list;
  try {
    const response = await fetch("/api/photos");
    list = await response.json();
    if (!response.ok) {
      showSavedLine(`The saved photos can't be read: ${list.error}`);
      return;
    }
  } catch {
    showSavedLine("The saved photos can't be read: coinbench stopped answering");
    return;
  }
  savedFolder = list.folder;
  savedPhotos = new Map(list.photos.map((entry) => [entry.file, entry]));
  const chosen = savedPhoto.value;
  const names = list.photos.map(({ file }) => file);
  const shown = Array.from(savedPhoto.options, (option) => option.value).slice(1);
  // An open dropdown is only touched when something has changed.
  if (names.join("\n") !== shown.join("\n")) {
    savedPhoto.replaceChildren(savedPhoto.options[0], ...names.map((file) => new Option(file, file)));
  }
  savedPhoto.value = savedPhotos.has(chosen) ? chosen : "";
  fromRecord.disabled = !savedPhotos.get(savedPhoto.value)?.profile;
  if (fromRecord.disabled && fromRecord.selected) {
    jpegProfile.value = "";
  }
  showSavedLine(describePhoto(savedPhotos.get(savedPhoto.value)));
  showBusy();
}

// A screen reader reads the line out each time it is written.
function showSavedLine(text) {
  if (savedLine.textContent !== text) {
    savedLine.textContent = text;
  }
}

// describePhoto says what a saved photo has.
function describePhoto(entry) {
  if (!entry) {
    return savedPhotos.size === 0 ? `No saved photos in ${savedFolder}` : "";
  }
  if (entry.sameName) {
    return `${nameList.format([entry.file, ...entry.sameName].sort())} have the same name. Move one away.`;
  }
  if (entry.recordError) {
    return `Its photo record can't be read: ${entry.recordError}`;
  }
  if (!entry.profile) {
    return entry.jpeg ? "A JPEG without a photo record. coinbench doesn't know what it was made with." : "No JPEG yet";
  }
  if (!entry.jpeg) {
    return `No JPEG, only a photo record for the profile ${entry.profile}`;
  }
  // A profile can leave its JPEG level out.
  if (entry.jpegLevel === undefined) {
    return `JPEG made with the profile ${entry.profile}`;
  }
  return `JPEG made with the profile ${entry.profile}, background at ${entry.jpegLevel}`;
}

// choosePhoto chooses the profile for a photo that was just chosen: the copy in
// its record if that loads, else the one kept. The brightness is for one JPEG.
function choosePhoto() {
  const entry = savedPhotos.get(savedPhoto.value);
  fromRecord.disabled = !entry?.profile;
  jpegProfile.value = entry?.profile ? fromRecord.value : kept;
  jpegLevel.value = "";
  showSavedLine(describePhoto(entry));
}

// jpegRequest returns what Make JPEG sends. Without a profile the server
// uses the copy in the record, and without a level the profile's.
function jpegRequest() {
  return {
    file: savedPhoto.value,
    profile: fromRecord.selected ? undefined : jpegProfile.value,
    jpegLevel: jpegLevel.value === "" ? undefined : jpegLevel.valueAsNumber,
  };
}

async function makeJPEG(request) {
  making = true;
  showBusy();
  jpegQuestion.hidden = true;
  showNote(savedNote, "Making the JPEG");
  const { lines, body } = await sendJPEG(request);
  captures++;
  running = body?.running ?? "";
  // Whatever the answer, as the folder may have changed.
  await readSavedPhotos();
  making = false;
  showBusy();
  showNote(savedNote, ...lines);
  if (body?.exists) {
    askReplace(request, body.exists);
  }
}

// sendJPEG returns the note's lines for what became of the JPEG, and the
// server's answer if there is one.
async function sendJPEG(request) {
  try {
    const response = await fetch("/api/jpegs", {
      method: "POST",
      body: JSON.stringify(request),
    });
    const body = await response.json();
    if (!response.ok) {
      return { lines: body.exists ? [] : [`Not made: ${body.error}`], body };
    }
    const { file, jpeg, folder, profile, jpegLevel, exposureError, large, recordError } = body;
    const made = [`Made ${jpeg} from ${file} in ${folder}, background at ${jpegLevel}`, exposureLine(profile, exposureError)];
    if (large) {
      made.push("Warning: that is a lot. The profile may not match how this photo was taken.");
    }
    if (recordError) {
      made.push(`No photo record: ${recordError}`);
    }
    return { lines: made, body };
  } catch {
    return { lines: ["coinbench stopped answering. The JPEG may still have been made."] };
  }
}

// askReplace asks whether to replace the file that is there, and names what
// would be lost.
function askReplace(request, exists) {
  askedJPEG = request;
  const entry = savedPhotos.get(request.file);
  const name = request.profile ?? entry?.profile;
  const made = request.jpegLevel === undefined ? `the profile ${name}` : `the profile ${name}, background at ${request.jpegLevel}`;
  let text = `${exists} is already there. Replace it with a JPEG made with ${made}?`;
  if (exists.endsWith(".json")) {
    text = `${exists}, a photo record without its JPEG, is already there. Replace it and make a JPEG with ${made}?`;
  } else if (entry?.recordError) {
    text += " Its photo record can't be read. It is replaced too.";
  } else if (!entry?.profile) {
    text += " It has no photo record, so coinbench can't make the old one again.";
  }
  document.getElementById("jpeg-question-text").textContent = text;
  jpegQuestion.hidden = false;
  jpegKeep.focus();
}

// readProfiles replaces the copies of the profiles with what the list says.
// Only the first list fills the dropdown, so an open one is never disturbed.
// Photos work without it.
async function readProfiles() {
  let read;
  try {
    const response = await fetch("/api/profiles");
    const body = await response.json();
    if (!response.ok) {
      cantReadProfiles(body.error);
      return;
    }
    read = new Map(body.profiles.map((item) => [item.name, item]));
  } catch {
    cantReadProfiles("the list of profiles could not be read");
    return;
  }
  profiles = read;
  if (!listed) {
    listed = true;
    for (const name of profiles.keys()) {
      addOption(name);
    }
  }
  if (profileNote.textContent.startsWith(cantList)) {
    profileNote.textContent = "";
  }
  unlisted = "";
  showRegion();
  showDiffers();
}

// cantReadProfiles keeps the copies. The note says why only when the failure
// starts, so a screen reader reads it once.
function cantReadProfiles(reason) {
  if (!unlisted) {
    profileNote.textContent = cantList + reason;
  }
  unlisted = reason;
  showRegion();
}

// addOption adds a profile to both dropdowns in its place among the profiles,
// unless it is there.
function addOption(name) {
  for (const select of [profile, jpegProfile]) {
    const options = Array.from(select.options);
    if (options.some((option) => option.value === name)) {
      continue;
    }
    const next = options.find((option) => option.value > name && option !== fromRecord);
    select.add(new Option(name, name), next);
  }
}

// createProfile makes a profile with the camera's settings, and returns what the
// note says about it. The profile that is chosen stays chosen.
async function createProfile(name) {
  const problem = await sendChanges();
  if (problem) {
    return `Not made: ${problem}`;
  }
  try {
    const response = await fetch("/api/profiles", {
      method: "POST",
      body: JSON.stringify({ name }),
    });
    const made = await response.json();
    if (!response.ok) {
      return `Not made: ${made.error}`;
    }
    // It is there already if its file was deleted elsewhere, or if a list
    // has brought it.
    addOption(made.name);
    profiles.set(made.name, made);
    newName.value = "";
    const aperture = made.aperture ? `aperture ${made.aperture}` : "aperture not set";
    return `Made the profile ${made.name} with ISO ${made.iso}, ${aperture}, shutter ${made.shutter}. ` +
      "It has no sampling region and no target yet, so it can't take photos.";
  } catch {
    return "coinbench stopped answering. The profile may still have been made.";
  }
}

// deleteProfile deletes the chosen profile, and returns what the note says about it.
async function deleteProfile() {
  const name = profile.value;
  try {
    const response = await fetch(`/api/profiles/${encodeURIComponent(name)}`, { method: "DELETE" });
    // With 404 it was deleted elsewhere.
    if (!response.ok && response.status !== 404) {
      const { error } = await response.json();
      return `Not deleted: ${error}`;
    }
  } catch {
    return "coinbench stopped answering. The profile may still have been deleted.";
  }
  profiles.delete(name);
  // Without its option a dropdown goes back to its first choice.
  for (const select of [profile, jpegProfile]) {
    Array.from(select.options).find((option) => option.value === name)?.remove();
  }
  if (kept === name) {
    kept = "";
  }
  jpegQuestion.hidden = true;
  profileChanged();
  showDiffers();
  profile.focus();
  return `Deleted the profile ${name}`;
}

// profileChanged closes the questions, which are about the profile that was chosen.
function profileChanged() {
  question.hidden = true;
  deleteQuestion.hidden = true;
  deleteButton.disabled = profile.value === "";
  showRegion();
}

// showRegion outlines the chosen profile's sampling region on the picture, in
// the part of the frame that the picture shows. The picture's box clips it, and
// has no height without the picture. The line in the box says the same in words.
function showRegion() {
  const chosen = profiles.get(profile.value);
  const region = chosen?.samplingRegion;
  regionOutline.hidden = !region || unlisted !== "" || !view;
  if (!regionOutline.hidden) {
    const shown = shownPart();
    const percent = (n) => `${n * 100}%`;
    regionOutline.style.left = percent((region.x - shown.x) / shown.w);
    regionOutline.style.top = percent((region.y - shown.y) / shown.h);
    regionOutline.style.width = percent(region.w / shown.w);
    regionOutline.style.height = percent(region.h / shown.h);
  }
  regionText.hidden = profile.value === "";
  const text = describeRegion(chosen);
  if (regionText.textContent !== text) {
    regionText.textContent = text;
  }
}

// describeRegion says what the profile's file has as its sampling region.
function describeRegion(chosen) {
  if (unlisted) {
    return cantList + unlisted;
  }
  if (!chosen) {
    return "This profile can't be used: its file is gone";
  }
  if (chosen.error) {
    return `This profile can't be used: ${chosen.error}`;
  }
  if (!chosen.samplingRegion) {
    return "No sampling region yet.";
  }
  const { x, y, w, h } = chosen.samplingRegion;
  const percent = (n) => `${Number((n * 100).toFixed(1))}%`;
  return `Sampling region: left ${percent(x)}, top ${percent(y)}, width ${percent(w)}, height ${percent(h)} of the frame.`;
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
  showRegion();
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
    profileBox.hidden = !watched;
    photo.hidden = !watched;
    if (!watched) {
      exposure.hidden = true;
      magnify.hidden = true;
    }
    // During a photo each read of the camera would wait for it, and fail. The
    // lists ask the camera nothing. The photos are listed when their box shows.
    const reads = watched && !busy ? [readSettings(), readView()] : [];
    reads.push(readProfiles());
    if (savedBox.hidden) {
      savedBox.hidden = false;
      reads.push(readSavedPhotos());
    }
    await Promise.all(reads);
  } catch {
    camera.textContent = "coinbench is not running";
    hideLive();
    exposure.hidden = true;
    magnify.hidden = true;
    profileBox.hidden = true;
    photo.hidden = true;
    savedBox.hidden = true;
    jpegQuestion.hidden = true;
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
  if (magnify.hidden || levels.disabled || view.choices.length < 2) {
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
  // Without a profile the request has none.
  takePhoto({ id: coinID.value, side: photoForm.elements.side.value, profile: profile.value || undefined });
});

// The question is about the id, the side and the profile of its photo.
photoForm.addEventListener("input", () => {
  question.hidden = true;
});

profile.addEventListener("change", () => {
  // The note that the profiles can't be read stays until they can.
  if (!profileNote.textContent.startsWith(cantList)) {
    profileNote.textContent = "";
  }
  profileChanged();
  setProfile();
  showDiffers();
});

setButton.addEventListener("click", setProfile);

// A held Enter on another button can move the focus to one of these. It takes no
// photo, makes and deletes no profile, and makes no JPEG.
for (const element of [takeButton, profileBox, savedBox]) {
  element.addEventListener("keydown", (event) => {
    if (event.repeat && event.key === "Enter") {
      event.preventDefault();
    }
  });
}

// Enter in the name field submits the form too.
document.getElementById("new-profile").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (creating) {
    return;
  }
  creating = true;
  // Emptied first, so a screen reader reads the same answer out again.
  profileNote.textContent = "";
  profileNote.textContent = await createProfile(newName.value);
  creating = false;
});

deleteButton.addEventListener("click", () => {
  document.getElementById("delete-question-text").textContent =
    `Delete the profile ${profile.value}? Its target and tint are lost.`;
  deleteQuestion.hidden = false;
  keepProfile.focus();
});

document.getElementById("delete").addEventListener("click", async () => {
  profileNote.textContent = "";
  profileNote.textContent = await deleteProfile();
});

keepProfile.addEventListener("click", () => {
  deleteQuestion.hidden = true;
  deleteButton.focus();
});

document.getElementById("replace").addEventListener("click", () => {
  takePhoto({ ...asked, replace: true });
});

document.getElementById("keep").addEventListener("click", () => {
  question.hidden = true;
  takeButton.focus();
});

savedForm.addEventListener("submit", (event) => {
  event.preventDefault();
  // Emptied first, so a screen reader reads the same answer out again.
  showNote(savedNote);
  if (savedPhoto.value === "") {
    showNote(savedNote, "Not made: choose a photo first");
  } else if (jpegProfile.value === "") {
    showNote(savedNote, "Not made: choose a profile first");
  } else {
    makeJPEG(jpegRequest());
  }
});

// The question is about the photo, the profile and the brightness of its JPEG.
savedForm.addEventListener("input", () => {
  jpegQuestion.hidden = true;
});

savedPhoto.addEventListener("change", choosePhoto);

jpegProfile.addEventListener("change", () => {
  if (!fromRecord.selected) {
    kept = jpegProfile.value;
  }
});

document.getElementById("jpeg-replace").addEventListener("click", () => {
  makeJPEG({ ...askedJPEG, replace: true });
});

// A wheel turn over the focused field would change the brightness, as if typed.
jpegLevel.addEventListener("wheel", () => {
  jpegLevel.blur();
});

jpegKeep.addEventListener("click", () => {
  jpegQuestion.hidden = true;
  makeButton.focus();
});

// Pointer events come from a mouse and from a touch screen. A screen reader
// can change a dropdown or press a button without either.
for (const type of ["pointerdown", "pointermove", "keydown", "wheel", "change", "click"]) {
  addEventListener(type, noteInput);
}

// The sharpness of live view. The server scores the newest frame of the
// page's stream. The page shows the mean of the last few new frames, and the
// highest such mean as the best. The best starts over whenever the picture
// stops being comparable, which the key of each round tells.
const sharpnessPace = 333;
// After this many answers in a row for a frame that was counted, the line says
// "not read".
const sharpnessRepeats = 3;
const sharpnessWindow = 3;
// After a change of view, part or exposure, or a photo, the camera can still send the old view.
const sharpnessSettle = 1000;
// The least time between two readings aloud.
const readAloudGap = 3000;
const sharpnessLine = document.getElementById("sharpness");
const sharpnessText = document.getElementById("sharpness-text");
const readAloud = document.getElementById("read-aloud");
const sharpnessNote = document.getElementById("sharpness-note");
let sharpnessStream;
let sharpnessKey;
let scores = [];
let best;
// The frame of the last answer that counted, and the answers for it since.
let lastFrame;
let repeats = 0;
let settleUntil = 0;
// What the note last said and when, since it was last emptied.
let said;

function startOver() {
  scores = [];
  best = undefined;
  lastFrame = undefined;
  repeats = 0;
}

// scoredPart returns the part of the camera's frame that the picture shows,
// for the request. Empty for the whole frame.
function scoredPart() {
  if (!enlarged) {
    return "";
  }
  const { part } = view;
  const shown = shownPart();
  const share = (value) => Math.round(value * 10000) / 10000;
  return `&x=${share((shown.x - part.x) / part.w)}&y=${share((shown.y - part.y) / part.h)}` +
    `&w=${share(shown.w / part.w)}&h=${share(shown.h / part.h)}`;
}

// What the score depends on. Undefined while the page asks nothing.
function sharpnessKeyNow() {
  if (live.hidden || stream === "" || !view) {
    return undefined;
  }
  // What the camera has, not what the dropdowns show.
  const values = settings ? [settings.iso.value, settings.shutter.value, settings.aperture.value] : [];
  return JSON.stringify([stream, view.zoom, view.part, scoredPart(), values]);
}

// reading returns the number that the line shows. Undefined without scores.
function reading() {
  return scores.length > 0 ? scores.reduce((sum, n) => sum + n) / scores.length : undefined;
}

function showSharpness() {
  // From 9.95 on one decimal would round to 10.0.
  const number = (n) => n.toFixed(n < 9.95 ? 1 : 0);
  const now = reading();
  let text = now === undefined ? "Sharpness not read" : `Sharpness ${number(now)}`;
  if (best !== undefined) {
    text += `, best ${number(best)}`;
  }
  if (sharpnessText.textContent !== text) {
    sharpnessText.textContent = text;
  }
  sharpnessLine.hidden = false;
}

async function sharpnessRound(now) {
  const key = sharpnessKeyNow();
  if (key === undefined) {
    sharpnessLine.hidden = true;
    return;
  }
  if (key !== sharpnessKey) {
    sharpnessKey = key;
    startOver();
    // A new stream has no frame from before. Until it has one it says 404.
    if (stream !== sharpnessStream) {
      sharpnessStream = stream;
      sharpnessLine.hidden = true;
    } else {
      settleUntil = now + sharpnessSettle;
      if (!sharpnessLine.hidden) {
        showSharpness();
      }
    }
  }
  let response;
  let body;
  try {
    response = await fetch(`/api/sharpness?stream=${stream}${scoredPart()}`);
    body = response.status === 404 ? undefined : await response.json();
  } catch {
    // A failed request, or a body that is not JSON.
  }
  // From before a change, or no frame yet: nothing changes.
  if (sharpnessKeyNow() !== key || response?.status === 404) {
    return;
  }
  const good = response?.ok && Number.isFinite(body?.sharpness) && body.sharpness >= 0 &&
    Number.isInteger(body.frame) && body.frame >= 1;
  if (now < settleUntil) {
    // It can be of the old view, so it must not count later either.
    if (good) {
      lastFrame = body.frame;
    }
    return;
  }
  if (!good) {
    scores = [];
    // A request that failed has no answer, and a hidden line waits for one.
    if (response || !sharpnessLine.hidden) {
      showSharpness();
    }
    return;
  }
  // During a photo no frame counts: the page learns of its end after the first
  // frame that follows it.
  if (busy || body.frame === lastFrame) {
    repeats++;
    // A stalled stream never shows as a live number.
    if (repeats >= sharpnessRepeats) {
      scores = [];
      showSharpness();
    }
    return;
  }
  lastFrame = body.frame;
  repeats = 0;
  scores = [...scores, body.sharpness].slice(-sharpnessWindow);
  if (scores.length === sharpnessWindow) {
    best = Math.max(best ?? 0, reading());
  }
  showSharpness();
}

// moved says whether a number differs from the one last read aloud by a step
// of its last digit. A steady number on a rounding edge doesn't.
function moved(from, to) {
  if (from === undefined || to === undefined) {
    return from !== to;
  }
  return Math.abs(to - from) >= (to < 9.95 ? 0.1 : 1);
}

// The note is read aloud each time it is written.
function readSharpnessAloud(now) {
  if (!readAloud.checked || sharpnessLine.hidden) {
    if (sharpnessNote.textContent !== "") {
      sharpnessNote.textContent = "";
    }
    said = undefined;
    return;
  }
  // Quiet during a photo. "Not read" in the settle time would only hold the
  // new number back.
  if (busy || now < settleUntil) {
    return;
  }
  const number = reading();
  if (said && (now - said.at < readAloudGap || !(moved(said.number, number) || moved(said.best, best)))) {
    return;
  }
  sharpnessNote.textContent = sharpnessText.textContent;
  said = { at: now, number, best };
}

// It sets its next timer after the answer, so requests never pile up.
async function measure() {
  const now = Date.now();
  try {
    await sharpnessRound(now);
    readSharpnessAloud(now);
  } finally {
    setTimeout(measure, sharpnessPace);
  }
}

document.getElementById("reset-best").addEventListener("click", () => {
  best = undefined;
  if (!sharpnessLine.hidden) {
    showSharpness();
  }
});

measure();

// Only the button ends a pause. If input did, a mouse crossing the window would.
document.getElementById("start").addEventListener("click", () => {
  paused.hidden = true;
});

update();
