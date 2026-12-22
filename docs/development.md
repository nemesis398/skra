# Development

## 🧪 The harness

The tests never touch your real CUPS. `make harness-up` starts a rootless
Podman container with its own CUPS and a virtual IPP Everywhere printer, and
its socket appears at `.dev/run/cups.sock`.

```sh
make test          unit tests, no container needed
make integration   starts the harness, then runs every test against it
make dev           skra on 127.0.0.1:7631 against the harness, with the fake scanner
make harness-down  remove the container
```

`make dev` is how to look at the interface without a printer of your own. The
screenshots in the README come from it. `dev/harness/README.md` has the details.

### Checking the page scripts by hand

The page scripts in `web/static` have no test suite and the repo has no
JavaScript toolchain, so these checks are run by a person. The first four and the sixth
run against `make dev`; the fifth needs `paperless` in your own config. Open
`http://127.0.0.1:7631/printers` in a browser. They need two printers for the
second check, so add one in the harness first, for example
`lpadmin -h .dev/run/cups.sock -p Second -E -m everywhere -v ipp://localhost:8631/ipp/print`.

1. **A stale panel does not undo a change.** Open Virtual-MFC's settings. In a
   terminal run `lpadmin -h .dev/run/cups.sock -p Virtual-MFC -L Hall`. Change
   only the description in the panel and save. The location is still `Hall`
   afterward, because only the field you touched is sent.
2. **Two quick settings clicks show the later one.** In the developer tools,
   throttle the network to slow 3G, then click `settings` on one printer and
   at once on the other. When both answers are in, the panel belongs to the
   printer you clicked second, and its row is the highlighted one.
3. **Clean asks first.** This needs a printer that lists Clean under
   maintenance, which the harness printer does not. On one that does, click
   Clean: a dialog asks "Clean the print heads?" and Not now sends nothing.
4. **The stream comes back on its own.** Stop skra, start it again after a
   few seconds and leave the tab alone. The footer says it lost the connection
   and then returns to its usual text without a reload. Make the browser give
   up for real by answering `/events` with an error status for a while (a
   throwaway server on the same port that returns 503 does it) and then start
   skra: the page reconnects within about five seconds.
5. **Send with Paperless away.** Turn off Wi-Fi and NetBird, scan a page and
   send it to Paperless: the row says Paperless does not answer, and the scan
   stays. Turn both on again and send once more: Paperless holds one
   document, not two.
6. **A print preset fills the row and prints nothing.** On the Overview pick
   Draft in the preset row: the quality becomes draft and a line names the
   fields that came from the preset. Change the sides by hand and that field
   leaves the line. Switch printers and wait for the page to update: the pick
   and its line are still there. Reload the page: it starts at no preset.
   Nothing was sent to a printer at any point. Open the Scan tab and check
   that its preset row works as before.
7. **The scanner list comes from the cache and wakes.** Open the Scan tab once,
   then reload it with the network throttled so `/scan/scanners` takes a few
   seconds. The last scanners and their form show at once from
   `/scan/scanners?cached=1`; pick a scanner or a preset while the search runs
   behind them. The pick stays if the scanner is still in the fresh list, a
   preset that waits for its scanner still gets it, and the form is loaded
   again only when the picked scanner changed. Return a fresh list without the
   scanner of the shown scan from a local override: it stays in the list, while
   another scanner that is gone leaves it. To see the wake retry, answer
   `/scan/scanners` with
   `<span class="wait" data-unanswered="1">No scanner answered in time. Press look again.</span>`:
   the page says `The scanner is waking up. Asking again.` and asks once more
   after three seconds. A second unanswered answer does not ask again, and
   with the tab hidden at three seconds it asks nothing.

## ⚡ Budgets

Each one is a test in `internal/web/budget_test.go`, run by `make integration`.

| Path | Budget | Measured against the harness |
| --- | --- | --- |
| Any page, server time | p95 under 50 ms | under 1 ms |
| A CUPS action (hold, release) | p95 under 150 ms | about 1 ms |
| Page, style and script together | under 200 KB | 55 KB |
| Resident memory, idle | under 50 MB | about 22 MB |
| Timers and polling with no page open | none | the idle timer only |

While a page is open, skra asks CUPS every 2 seconds and the printers
themselves every 5 seconds, and pushes only what changed. When the last page
closes or hides, all of that stops. The one timer left is the idle timer that
ends the process.
