"use strict";

const camera = document.getElementById("camera");
const live = document.getElementById("live");

async function readStatus() {
  const response = await fetch("/api/status");
  if (!response.ok) {
    throw new Error(`status ${response.status}`);
  }
  return response.json();
}

function describe({ connected, model, error }) {
  if (connected) {
    return error ? `${model}: ${error}` : model;
  }
  return `No camera: ${error || "connecting"}`;
}

function showLive() {
  if (live.hidden) {
    live.src = "/live.mjpg";
    live.hidden = false;
  }
}

function hideLive() {
  live.hidden = true;
  live.removeAttribute("src");
}

async function update() {
  try {
    const status = await readStatus();
    camera.textContent = describe(status.camera);
    if (status.camera.connected) {
      showLive();
    } else {
      hideLive();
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
