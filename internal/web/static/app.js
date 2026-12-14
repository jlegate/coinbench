"use strict";

// Live view pauses after this long without input, so the sensor can cool down.
const idleLimit = 10 * 60 * 1000;

const camera = document.getElementById("camera");
const live = document.getElementById("live");
// The page is paused while this note shows.
const paused = document.getElementById("paused");

// The id of the stream that the picture shows.
let stream = "";
let lastInput = Date.now();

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
  } catch {
    camera.textContent = "coinbench is not running";
    hideLive();
  }
  setTimeout(update, 1000);
}

// The next update() starts it again.
live.addEventListener("error", hideLive);

function noteInput() {
  lastInput = Date.now();
}

// Pointer events come from a mouse and from a touch screen.
for (const type of ["pointerdown", "pointermove", "keydown", "wheel"]) {
  addEventListener(type, noteInput);
}

// Only the button ends a pause. If input did, a mouse crossing the window would.
document.getElementById("start").addEventListener("click", () => {
  noteInput();
  paused.hidden = true;
});

update();
