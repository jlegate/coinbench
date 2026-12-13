"use strict";

const camera = document.getElementById("camera");

async function readStatus() {
  const response = await fetch("/api/status");
  if (!response.ok) {
    throw new Error(`status ${response.status}`);
  }
  return response.json();
}

async function update() {
  try {
    const status = await readStatus();
    camera.textContent = status.camera.connected ? "Camera connected" : "No camera: connecting";
  } catch {
    camera.textContent = "coinbench is not running";
  }
  setTimeout(update, 1000);
}

update();
