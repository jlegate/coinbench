"use strict";

const camera = document.getElementById("camera");
const live = document.getElementById("live");

// The id of the stream that the picture shows.
let stream = "";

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
  try {
    const status = await readStatus();
    camera.textContent = describe(status.camera);
    if (!status.camera.connected) {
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

update();
