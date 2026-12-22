// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- borderless cards ---
// A held PDF whose pages are cut cards prints in passes, one from either end of a
// side. This panel shows for each pass how the card has to lie in the tray, and
// starts it. The server knows the passes and how far they are; what is picked by
// hand here is only the step to go on with.
let cardRun = null; // the answer of the server: {card, cards, steps, turn, step, state, text}
let cardAt = 0; // the step that is shown
let cardPoll = null;
let cardStale = false; // a press did not get through, so the server is asked how it stands

function cardEls() {
  return {
    panel: $("card"),
    where: $("card-where"),
    pics: $("card-pics"),
    todo: $("card-do"),
    msg: $("card-msg"),
    print: $("card-print"),
    on: $("card-on"),
    again: $("card-again"),
    stop: $("card-stop"),
    offer: $("held-card"),
    plain: $("held-print"),
  };
}

function cardBusy() {
  return cardRun?.state === "printing";
}

// cardOffer makes the borderless card the first choice for a file and a printer
// that can do it.
function cardOffer() {
  const e = cardEls();
  if (!e.offer) return;
  const p = parseList($("opts")?.dataset.printers).find((x) => x.name === opts.printer);
  const can = Boolean(held?.id && held.card && p?.card);
  e.offer.hidden = !can;
  e.plain.classList.toggle("go", !can);
  e.plain.textContent = can ? "print normally" : "print";
}

function showCard(open) {
  const e = cardEls();
  if (!e.panel) return;
  e.panel.hidden = !open;
  for (const id of ["held-pages", "held-more", "held-actions"]) $(id).hidden = open;
  $("drop").classList.toggle("has-card", open); // the print row does not count for a card
}

// closeCard forgets the card. The file itself is held.js's.
function closeCard() {
  clearTimeout(cardPoll);
  cardPoll = null;
  cardRun = null;
  cardStale = false;
  showCard(false);
  cardOffer();
}

// cardAsk sends a request about the card and shows what comes back. It returns
// false when the server refused.
async function cardAsk(path, fields, button) {
  const file = held;
  if (button) button.disabled = true;
  if (path) cardStale = true; // from the press on, the printer may have the pass
  try {
    const url = `/print/file/${encodeURIComponent(file.id)}/card${path}`;
    const res = fields ? await post(url, new URLSearchParams(fields)) : await fetch(url);
    if (!res.ok) {
      const text = (await res.text()).trim() || `skrá answered ${res.status}.`;
      if (held !== file) return false;
      say(text, true);
      cardRefused(Boolean(fields), res.status, text);
      return false;
    }
    const run = await res.json();
    if (held !== file) return false;
    // An answer that tells nothing new leaves the step that was picked by hand.
    const old = cardRun;
    cardRun = run;
    cardStale = false;
    if (!old || old.turn !== run.turn || old.state !== run.state) {
      cardAt = { done: run.step + 1, ready: 0 }[run.state] ?? run.step;
    }
  } catch (err) {
    if (held !== file) return false;
    say("Could not reach skrá. Is it still running?", true);
    cardRefused(Boolean(fields), 0, "");
    return false;
  } finally {
    if (button) button.disabled = false;
  }
  renderCard();
  if (cardBusy()) cardWatch();
  return true;
}

// cardRefused goes on after a request that failed. A press may have counted all the
// same, so the server is asked how the card stands. When it no longer knows the
// card, the panel says so and gives its buttons back.
function cardRefused(press, status, text) {
  if (!cardRun) return;
  if (!press && (status === 404 || status === 409)) {
    cardStale = false;
    cardRun = { ...cardRun, state: "failed", text };
    renderCard();
    return;
  }
  cardStale = true;
  cardWatch();
}

function cardWatch() {
  clearTimeout(cardPoll);
  cardPoll = setTimeout(() => {
    if (held && (cardBusy() || cardStale)) cardAsk("");
  }, 1500);
}

function startCard(n, button) {
  return cardAsk("", { printer: opts.printer, card: String(n) }, button);
}

// cardPicture draws a side of the card as it lies before you: up is into the
// printer. parts are the passes to show, each one full or pale.
function cardPicture(page, right, parts, above, below) {
  const fig = document.createElement("figure");
  fig.className = "card-lie";
  const sheet = document.createElement("div");
  sheet.className = "card-sheet";
  for (const part of parts) {
    const img = document.createElement("img");
    img.alt = "";
    img.src = `/print/file/${encodeURIComponent(held.id)}/page/${page}`;
    img.className = right ? "right" : "left";
    if (part.half) img.classList.add(part.right ? "half-right" : "half-left");
    if (part.pale) img.classList.add("pale");
    sheet.append(img);
  }
  const text = (words) => {
    const line = document.createElement("div");
    line.textContent = words;
    return line;
  };
  fig.append(text(above), sheet, text(below));
  return fig;
}

// cardParts are the passes of the side of step at: those before it are printed,
// and the one that comes is pale.
function cardParts(at) {
  const { steps } = cardRun;
  const side = steps.filter((s) => s.page === steps[at].page);
  return steps
    .slice(0, at + 1)
    .filter((s) => s.page === steps[at].page)
    .map((s) => ({ right: s.right, half: side.length > 1, pale: s === steps[at] }));
}

function renderCardStep(e) {
  const { steps } = cardRun;
  const step = steps[cardAt];
  const before = steps[cardAt - 1];
  const lever = "push it all the way in with the lever";
  const turned = before && before.back !== step.back;
  e.pics.replaceChildren();
  if (!before) {
    e.todo.textContent = `Put a fresh card into the bypass tray and ${lever}.`;
  } else if (!turned) {
    e.todo.textContent = `Put the card back in with the same side up, but turned around, the printed end towards you, and ${lever}.`;
  } else {
    // Turned like a page, the ends stay where they are and left and right change
    // places, so the front lies the other way round than the back.
    e.todo.textContent = `Let the ink dry for about five minutes. Lay the card down as in the first picture, turn it over like the page of a book, and ${lever}.`;
    const whole = [{ half: false, pale: false }];
    e.pics.append(cardPicture(before.page, !step.right, whole, "1. front up", "towards you"));
    const turn = document.createElement("span");
    turn.className = "card-turn";
    turn.textContent = "turn it over →";
    e.pics.append(turn);
  }
  e.pics.append(cardPicture(step.page, step.right, cardParts(cardAt), `${turned ? "2. " : ""}↑ into the printer`, "towards you"));
}

function renderCard() {
  const e = cardEls();
  if (!e.panel || !cardRun) return;
  const { steps, card, cards, state, text } = cardRun;
  const busy = cardBusy();
  const finished = cardAt >= steps.length;
  const more = card + 1 < cards;
  const which = cards > 1 ? `card ${card + 1} of ${cards} · ` : "";
  if (finished) {
    e.where.textContent = `${which}printed`;
    e.pics.replaceChildren();
    e.todo.textContent = steps.length ? "This card is done." : "This card has nothing to print.";
  } else {
    e.where.textContent = `${which}${steps[cardAt].back ? "back" : "front"} · step ${cardAt + 1} of ${steps.length}`;
    renderCardStep(e);
  }
  if (busy) e.todo.textContent = "The printer is on it. This takes about a minute.";
  e.msg.textContent = text ? text + (busy ? " To stop this pass, cancel it at the printer." : "") : "";
  e.msg.hidden = !text;
  e.print.hidden = busy || (finished && !more);
  e.print.textContent = finished ? "next card" : state === "failed" && cardAt === cardRun.step ? "print this step again" : "the card is in, print";
  e.on.hidden = busy || finished;
  e.again.hidden = busy || (cardAt === 0 && state === "ready");
  e.stop.hidden = busy;
  e.stop.textContent = finished && !more ? "done" : "stop";
  showCard(true);
  // The buttons change under the keyboard, but only an open question gets focus.
  if (!busy && !e.panel.contains(document.activeElement)) (e.print.hidden ? e.stop : e.print).focus();
}

if ($("card")) {
  const e = cardEls();
  e.offer.onclick = () => {
    if (held?.id) startCard(0, e.offer);
  };
  e.print.onclick = () => {
    if (!cardRun) return;
    if (cardAt >= cardRun.steps.length) startCard(cardRun.card + 1, e.print);
    else cardAsk("/print", { step: String(cardAt), turn: String(cardRun.turn) }, e.print);
  };
  e.on.onclick = () => {
    if (!cardRun) return;
    cardRun.text = "";
    cardAt++;
    renderCard();
  };
  e.again.onclick = () => {
    if (cardRun) startCard(cardRun.card, e.again);
  };
  e.stop.onclick = () => {
    // The press may have reached the printer, so the panel waits for the answer.
    if (cardStale) say("skrá has not answered yet whether this pass prints. Wait a moment.", true);
    else cancelHeld();
  };
  // The printer is picked in the row beside the file.
  for (const kind of ["click", "change"]) document.addEventListener(kind, () => setTimeout(cardOffer));
}
