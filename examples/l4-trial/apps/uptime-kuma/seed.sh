#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: the admin user and one HTTP monitor in Uptime Kuma. Its API is
# Socket.IO only, so the seed runs a short Node script inside the
# container with the socket.io-client package the image already ships.
# Idempotent: setup runs only while the server reports needSetup, and the
# monitor is added only when the monitor list lacks it.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

wait_http "http://127.0.0.1:$TRIAL_PORT/" 300
dc exec -T -e KUMA_USERNAME="$ADMIN_USERNAME" -e KUMA_PASSWORD="$ADMIN_PASSWORD" uptime-kuma node - <<'JS'
const { io } = require("socket.io-client");
const user = process.env.KUMA_USERNAME;
const pass = process.env.KUMA_PASSWORD;
const name = "refloat-trial";
const fail = (msg) => { console.error("uptime-kuma: " + msg); process.exit(1); };
const call = (socket, event, ...args) => new Promise((resolve) => socket.emit(event, ...args, resolve));
let greeted;
const ready = new Promise((resolve) => { greeted = resolve; });
const socket = io("http://localhost:3001", { transports: ["websocket"], reconnection: false });
let monitors = null;
setTimeout(() => fail("timeout after 60s"), 60000);
socket.on("monitorList", (list) => { monitors = Object.values(list); });
socket.on("connect_error", (err) => fail("connect: " + err.message));
// The server drops events sent before its first "info".
socket.on("info", () => greeted());
socket.on("connect", async () => {
  await ready;
  if (await call(socket, "needSetup")) {
    const res = await call(socket, "setup", user, pass);
    if (!res.ok) fail("setup: " + res.msg);
  }
  const login = await call(socket, "login", { username: user, password: pass, token: "" });
  if (!login.ok) fail("login: " + login.msg);
  for (let i = 0; monitors === null && i < 50; i++) await new Promise((r) => setTimeout(r, 200));
  if (monitors === null) fail("no monitor list after login");
  if (!monitors.some((m) => m.name === name)) {
    const res = await call(socket, "add", {
      type: "http", name, url: "http://localhost:3001", method: "GET",
      interval: 60, retryInterval: 60, maxretries: 0, timeout: 48,
      accepted_statuscodes: ["200-299"], notificationIDList: {},
      conditions: [], kafkaProducerBrokers: [], kafkaProducerSaslOptions: {}, rabbitmqNodes: [],
    });
    if (!res.ok) fail("add: " + res.msg);
  }
  console.log("uptime-kuma: monitor " + name + " present");
  process.exit(0);
});
JS
