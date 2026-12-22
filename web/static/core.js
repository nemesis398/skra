// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// The server puts its token into the page; every POST sends it back. The
// token is kept in the state directory, so it outlives an idle exit.
const token = document.querySelector('meta[name="skra-token"]').content;

const $ = (id) => document.getElementById(id);

// post sends body as JSON, or as it is when it is a FormData or a
// URLSearchParams, with the token.
async function post(url, body) {
  const headers = { "X-Skra-Token": token };
  let payload = body;
  if (!(body instanceof FormData) && !(body instanceof URLSearchParams)) {
    headers["Content-Type"] = "application/json";
    payload = JSON.stringify(body ?? {});
  }
  return fetch(url, { method: "POST", headers, body: payload });
}

// --- the footer message ---
// The footer shows what the server says about CUPS. An action's answer is shown
// over it for a few seconds; the footer is swapped on every poll, so the answer
// is put back after each swap until it expires.
let server = { text: "", bad: false };
let note = null;
let noteTimer = null;

function readServerMsg() {
  const el = $("msg");
  if (el) server = { text: el.textContent, bad: el.classList.contains("bad") };
  showMsg();
}

function showMsg() {
  const el = $("msg");
  if (!el) return;
  const m = note ?? server;
  el.textContent = m.text;
  el.classList.toggle("bad", m.bad);
}

// A note goes after a few seconds, unless hold is set: that one stays until
// the next say(), for a wait whose end is the answer.
function say(text, bad = false, hold = false) {
  note = { text, bad };
  showMsg();
  clearTimeout(noteTimer);
  if (hold) return;
  noteTimer = setTimeout(() => {
    note = null;
    showMsg();
  }, 8000);
}

// --- live updates ---
// One EventSource per visible page. The server sends the whole overview on
// connect and then only what changed, as HTML fragments that each replace the
// element with the same id as the event.
let source = null;
let retryTimer = null;
const slots = ["printers", "opts", "queue", "queues", "recent", "history", "need", "foot"];

function swap(id, html) {
  const el = $(id);
  if (!el) return;
  el.outerHTML = html;
  if (id === "foot") readServerMsg();
  if (id === "opts") renderOpts();
  if (id === "queues") markSelected();
}

function connect() {
  if (source) return;
  // The history, scan and settings tabs ask for their own fragments only.
  const page = document.body.dataset.page;
  source = new EventSource(["history", "scan", "settings"].includes(page) ? `/events?page=${page}` : "/events");
  for (const id of slots) {
    source.addEventListener(id, (e) => swap(id, e.data));
  }
  if (page === "scan") {
    source.addEventListener("open", () => (scanFresh = true));
    source.addEventListener("scan", (e) => scanEvent(e.data));
  }
  // The browser reconnects on its own, and the server then sends everything
  // again; until it does, say so instead of showing stale numbers quietly.
  // When the browser gives up (readyState CLOSED, for instance after the server
  // answered with something that is not a stream), it will not retry, so retry
  // from here every few seconds until the stream is back.
  source.onerror = () => {
    server = { text: "Lost the connection to skrá. Reconnecting.", bad: true };
    showMsg();
    if (source && source.readyState === EventSource.CLOSED) {
      disconnect();
      retryTimer = setTimeout(connect, 5000);
    }
  };
}

function disconnect() {
  clearTimeout(retryTimer);
  if (source) source.close();
  source = null;
}

// parseList reads the JSON list in a data attribute; a missing or broken one
// is an empty list.
function parseList(raw) {
  try {
    return JSON.parse(raw || "[]");
  } catch (err) {
    return [];
  }
}

// --- the confirm dialog ---
// One floating, framed dialog. It resolves false for the safe button or Escape
// and gives the focus back to where it was. For a plain confirm it resolves
// true; when choices ([[value, label], ...]) are given it resolves the picked
// value, with up to three as buttons and more as a select. restore is a
// selector for the button, because the poll may have swapped it for a new
// element while the dialog was open.
function confirmBox(title, text, yes, no, restore, choices, kind = "sure") {
  return new Promise((resolve) => {
    const d = $("dialog");
    const back = document.activeElement;
    $("dlg-title").textContent = title;
    $("dlg-text").textContent = text;
    $("dlg-yes").textContent = yes;
    $("dlg-yes").className = `btn ${kind}`; // red for what cannot be undone, the accent for the rest
    $("dlg-no").textContent = no;

    let picked = choices?.[0]?.[0];
    const box = $("dlg-choice");
    let first = $("dlg-no");
    box.replaceChildren();
    box.hidden = !choices;
    if (choices && choices.length > 3) {
      const select = document.createElement("select");
      select.setAttribute("aria-label", "Printer");
      for (const [v, label] of choices) select.append(new Option(label, v));
      select.onchange = () => (picked = select.value);
      box.append(select);
      first = select;
    } else if (choices) {
      const group = document.createElement("div");
      group.className = "seg";
      group.setAttribute("role", "group");
      const mark = () => {
        for (const b of group.children) {
          b.className = b.dataset.val === picked ? "on" : "";
          b.setAttribute("aria-pressed", String(b.dataset.val === picked));
        }
      };
      for (const [v, label] of choices) {
        const b = document.createElement("button");
        b.type = "button";
        b.dataset.val = v;
        b.textContent = label;
        b.onclick = () => {
          picked = v;
          mark();
        };
        group.append(b);
      }
      mark();
      box.append(group);
      first = group.children[0];
    }
    d.hidden = false;
    first.focus();
    const done = (v) => {
      d.hidden = true;
      d.onkeydown = $("dlg-yes").onclick = $("dlg-no").onclick = null;
      box.replaceChildren();
      box.hidden = true;
      const target = back?.isConnected ? back : restore && document.querySelector(restore);
      target?.focus?.();
      resolve(v && choices ? picked : v);
    };
    $("dlg-yes").onclick = () => done(true);
    $("dlg-no").onclick = () => done(false);
    d.onkeydown = (e) => {
      if (e.key === "Escape") done(false);
    };
  });
}

// --- actions ---
// Every action is a POST that answers with the sentence for the footer: the
// server's own words when it worked or when CUPS refused. The button that
// started it is off while the request runs and on again afterwards: the poll
// swaps a fragment only when its HTML changed, and a refused action changes
// nothing, so the swap cannot be what turns the button back on.
// sendRaw answers the Response, or null when skrá could not be reached; send
// answers whether the server did it.
async function sendRaw(url, body, button) {
  if (button) button.disabled = true;
  try {
    const res = await post(url, body);
    say((await res.text()).trim() || (res.ok ? "Done." : `skrá answered ${res.status}.`), !res.ok);
    return res;
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
    return null;
  } finally {
    if (button?.isConnected) button.disabled = false;
  }
}

async function send(url, body, button) {
  return (await sendRaw(url, body, button))?.ok ?? false;
}

async function moveJob(b) {
  const { job } = b.dataset;
  const targets = parseList(b.dataset.targets);
  if (targets.length === 0) return;
  const to = await confirmBox(b.dataset.moveTitle, `Choose the printer to move job ${job} to.`, b.dataset.moveLabel,
    "keep it here", `[data-act="move"][data-job="${job}"]`, targets.map((t) => [t.name, t.label]), "go");
  if (!to) return;
  await send(`/jobs/${encodeURIComponent(job)}/move`, new URLSearchParams({ to }), b);
}

async function jobAction(b) {
  const { act, job } = b.dataset;
  if (act === "move") return moveJob(b);
  if (b.dataset.confirm) {
    const ok = await confirmBox(b.dataset.confirmTitle, b.dataset.confirm, b.dataset.confirmLabel, "keep printing",
      `[data-act="${act}"][data-job="${job}"]`);
    if (!ok) return;
  }
  await send(`/jobs/${encodeURIComponent(job)}/${act === "reprint" ? "restart" : act}`, undefined, b);
}

async function testPage(b) {
  await send(`/printers/${encodeURIComponent(b.dataset.printer)}/testpage`, new URLSearchParams({ hold: String(opts.hold) }), b);
}

document.addEventListener("click", (e) => {
  const pick = e.target.closest("#cfg [data-pick], #sizes [data-pick], #add [data-pick]");
  if (pick) {
    for (const x of pick.parentElement.children) {
      x.classList.toggle("on", x === pick);
      x.setAttribute("aria-pressed", String(x === pick));
    }
    if (pick.parentElement.dataset.group === "driver") showDrivers(pick.dataset.pick === "choose");
    return;
  }
  const o = e.target.closest("[data-opt]");
  if (o) {
    const v = o.dataset.val;
    opts[o.dataset.opt] = v === "true" ? true : v === "false" ? false : v;
    renderOpts();
    return;
  }
  const b = e.target.closest("button[data-act]");
  if (!b) return;
  if (b.dataset.act.startsWith("log-")) logAction(b);
  else if (b.dataset.job) jobAction(b);
  else if (b.dataset.act === "testpage") testPage(b);
  else if (b.dataset.q) queueAction(b);
  else addAction(b);
});
