# skrá

[![License: AGPL-3.0-or-later](https://img.shields.io/badge/license-AGPL--3.0--or--later-cba6f7?style=flat-square&labelColor=313244)](LICENSE)

A small web service that replaces the CUPS web interface on a Linux laptop. It
shows your printers with live ink levels, prints a file you drop on the page,
manages the queue, adds and configures printers, reads the CUPS log, and scans
into a folder. It runs as your own user, listens on `127.0.0.1:7631` only, and
sleeps when nobody uses it: systemd starts it on the first request, and it
exits after five idle minutes.

![The overview: a file to print with a preset picked, the printer with its ink, the queue and the last prints](docs/overview.png)

![The printers tab with a queue's settings open](docs/printers.png)

![The scan tab: six pages from the fake scanner, one turned, filled from a preset and ready to send to Paperless](docs/scan.png)

![The settings tab: a scan preset open, with what it sets itself and what it takes over from its folder](docs/settings.png)

## 🖨️ What it does

- **Overview:** each printer with its state and ink levels, a test page button,
  and printing a PDF, JPEG, PNG or text file by dropping it on the page, with
  the sides, color, quality, paper size and number of copies the printer
  offers, or on hold. The page updates itself over Server-Sent Events while it
  is visible.
- **Queue:** hold, release, move to another printer and cancel your jobs.
  Canceling a job that is already printing asks first, and so does anything
  that destroys more than one job.
- **Printers:** find printers on the network and over USB, add one as a
  driverless queue or with a driver CUPS has, and remove one. A queue's
  settings cover description, location, address, paused or running, accepting
  jobs, sharing, default sides, color, quality and paper, and what to do when
  printing fails. Maintenance commands the printer offers, such as cleaning
  the print heads, sit beside them.
- **CUPS log:** the last lines of the `cups.service` journal, with a switch for
  the log level (warn, info or debug). Changing the level asks for your login
  password, because CUPS takes a change of `cupsd.conf` from no other user
  than root without one.
- **Scan:** scan from the feeder or the glass, see each page, turn or drop
  it, scan more, and save the pages as one PDF or as a PNG or JPEG file per
  page into a folder picked from the config, or send them to Paperless-ngx
  with a title, a document type and a correspondent. See [Scan](#-scan).
- **Presets and Settings:** a preset is a named set of scan or print options.
  Pick one on the Scan tab or in the print row, save the current options as a
  new one, and change, rename, move, copy, delete, export and import them in
  the Settings tab. See [Presets](#-presets).
- **History:** the finished jobs CUPS keeps, each with a reprint button.

Every action is recorded with the user who did it, in a SQLite file under the
state directory.

## 📠 Scan

The Scan tab lists the scanners it knows: the ones in `scanners` in the
config, and the ones the network announces through avahi as eSCL scanners,
over http (`_uscan._tcp`) or https (`_uscans._tcp`). It asks a scanner
nothing until you open the tab. Pick the source (feeder, feeder on both
sides, or glass), the color mode, the resolution and the paper size from what
that scanner says it can do, then press scan.

Each page shows as it arrives. Click a page to see it as large as the window,
also while the scan runs: a click on it there or `larger` zooms in, the arrow
keys go from page to page, and Escape closes it. Turn a page left or right, or
drop it, and press scan more to add pages from the same scanner at the same
resolution.
The save row shows the full path before anything is written, and it follows
the title as you type, for example
`~/Nextcloud/Documents/Scans/2026-11-14 Krankenkasse Beitragsbescheid.pdf`.
An empty title becomes the time of day. A save never overwrites a file: when
the name is taken, it adds ` (2)`. The saved files are mode `0600`. With
several folders in `scan_folders`, a list above the path picks one, and the
page remembers the last pick.

With `paperless` in the config, a switch picks between Folder and Paperless,
and the page remembers that choice too. Paperless takes the scan as one PDF
with a title, a document type and a correspondent, each picked from what
your account sees there. The line above the button names the host and the
account the token belongs to, so a wrong token shows before anything is
sent. A correspondent you type that matches none in the list, ignoring case,
is marked new and is made when you send. An empty title becomes
`Scan <date> <time>`.

The upload runs while you wait, so a refusal shows at once: Paperless away,
a token it refuses, a file it turns down or one too big for it. The scan then
stays, to send again or to save in a folder. Once Paperless has the file,
skrá waits in the background for it to be filed, up to 30 minutes, and the
page then says `In Paperless: <title> · open`. Meanwhile the scan is locked,
and an upload whose answer was lost counts as sent, so a scan never becomes
two documents.

Paperless splits a stack at separator sheets and ASN stickers, and every part
has the upload's file name. skrá therefore deletes the scan only when the
documents with that name hold at least as many pages as it sent; several
documents show one line, `In Paperless: <title>, 3 documents · open`, linked
to the first. When some documents are there but their pages fall short, and a
look that answered found no further one for 5 minutes (or the 30 minutes are
over), skrá keeps the scan, frees it, and says how many documents with how
many of the pages arrived. A token Paperless refuses after some documents came
ends it the same way, with the refusal said first. A part may have failed in
Paperless, for example on an ASN that exists already, and then it is only on
paper. Paperless drops separator sheets, so a stack with them always ends that
way: check the documents. If nothing is missing, discard the scan; if
something is, drop the pages that arrived and send the rest. Once a page was
added or dropped, the text says to check again which pages are missing.
Sending the whole scan again would file the pages twice.

A scan whose send ended partial or overdue also shows as a line with
`continue` and `discard` beside the filed ones, on every open Scan tab that
does not show it already, so the tab that sent it hears of it too.

Until you save or discard them, the pages wait in `scans/` under the state
directory. A scan you did not save, because you closed the page or skra
exited, shows at the top of the Scan tab the next time, with the time it
began and its pages, to continue or to discard.

To try it without a scanner, `make dev` starts a fake eSCL scanner on
`127.0.0.1:8632` and lists it as "skrá fake scanner". Its pages are white
sheets with one dark band. `dev/harness/README.md` shows how to make its
feeder run empty, jam or report busy.

Measured on a Brother MFC-J6975DW over Wi-Fi on 2026-11-22: three sheets
from the feeder on both sides, in gray at 300 dpi, gave the first page
after 11 seconds and all six after 28, about 3.5 seconds a page; a page
was 110 to 460 KB, and the four kept pages made a 1.3 MB PDF. One A4 page
from the glass in color at 600 dpi took 19 seconds and saved as a 1.1 MB
JPEG.

## 🎛️ Presets

A preset is a name for a set of options, so that a habit takes one pick
instead of five. There are two kinds. A scan preset holds a scanner, source,
color mode, resolution, paper size, file format, where to save, a folder, a
title, and for Paperless a document type and a correspondent. A print preset
holds a printer, sides, color, quality, paper size, a number of copies, and
whether the job is held. A preset need not set every field. A field it leaves
out, or sets to nothing, goes to the form's default. Only the scanner, the
printer and a title you typed by hand stay as they are.

Scan presets sit in folders, and a preset takes over what the folders above it
set, unless it sets the field itself. Print presets are one flat list.
skrá writes five presets on the first start: Paperwork, Text document and
Photo for scans, and Draft and Both sides gray for prints.

**Using one.** The Scan tab has a preset row above the form, and the print row
on the Overview has one beside the options. Picking a preset fills the fields
and shows which of them still hold its values. Change a field by hand and its
mark goes away. A pick that names another printer switches to that printer
first. A value the printer does not list stays at its default, and a line under
the row says so. A preset never prints and never scans: it fills the form and
you press the button. The page starts at no preset on every visit and
remembers nothing about the last pick. The `save as preset` button beside the
row writes the current options as a new preset, or as an update of the one
picked, and asks for a name first.

**The Settings tab.** It shows both trees. Each preset has an edit panel with a
row per field, where the value comes from, and a switch between taking the
value over and setting it there. The same panel renames a preset, moves it to
another folder (after showing which values would change), copies it and
deletes it. Folders are made here too.

**Export and import.** `export` downloads one preset as a small JSON file. It
holds the values the preset comes to, including the ones it takes from its
folders, so the file stands on its own. `import` takes such a file, up to
64 KiB, and adds it as a new preset. When the name is taken, skrá asks
whether to replace the preset that has it.

**Where they live.** In `presets.json` next to `config.json`, so
`~/.config/skra/presets.json` unless you moved the config. It has mode `0600`.
skrá never writes `config.json`. It reads `presets.json` on each request, so a
change by hand shows at the next click, and it keeps keys it does not know
through every write. Each edit is checked against the file as the page read
it. If the file changed in between, skrá writes nothing and asks you to reload.

## 📦 Install

You need Go, a running CUPS 2.4 and a systemd user session.

```sh
git clone https://github.com/nemesis398/skra.git
cd skra
make install-user
```

That builds the binary, copies it to `~/.local/bin/skra`, copies the two units
from `dist/` to `~/.config/systemd/user/`, and runs
`systemctl --user enable --now skra.socket`. Then open
<http://127.0.0.1:7631/>.

Only the socket is started. The service starts when the first request arrives,
exits after `idle_exit` without a request or an open page, and starts again
the next time you open the page. `make install-user` restarts a running
service so that it picks up a new binary.

To remove it, run `systemctl --user disable --now skra.socket skra.service`
and delete the three files.

## 🔑 CUPS rights

skra talks to CUPS over the local socket `/run/cups/cups.sock`, never over TCP.
Every request carries `Authorization: PeerCred <user>` and
`requesting-user-name <user>`. CUPS reads your user from the connection and
grants admin operations to members of `wheel` (or `lpadmin` or `sys` on other
distributions) without a password, and the YubiKey step in a CUPS web login
never comes into play.

The log-level switch is the one exception. It writes `cupsd.conf`, and CUPS
takes peer credentials for such a write from root alone, so for any other
user it asks for the login password. skra sends it once, with
`Authorization: Basic` on that one request over the local socket, and CUPS
checks it through PAM and the user against its `SystemGroup`. skra writes the
password nowhere: not to the action log, which records the old and the new
level, not to its own log, and not into any page or answer. It forgets the
password when the request is done. Running as root, skra asks for none.

The service adds no new rights: any program running as you can send the same
requests with `lpadmin` today. It adds a new door, and the door is guarded:

- It listens on `127.0.0.1` or `localhost` and refuses any other host in
  `listen`. Under socket activation it refuses to start on a socket that is
  not TCP on `127.0.0.1`, so a unit edited to `ListenStream=7631` fails
  instead of serving the network.
- Every request needs a `Host` of `127.0.0.1` or `localhost` with the port
  skra listens on (`7631` unless you change it), which stops DNS rebinding.
- Every request that changes something also needs the token in the
  `X-Skra-Token` header, and an `Origin` that is absent or the page's own.
  Anything else gets `403`. The token is 32 random bytes in `token` in the
  state directory, mode `0600`, so a page left open across an idle exit
  keeps working. skra refuses to start when that file is empty, short or
  open to the group or others; delete it, and the next start makes a new
  one.
- Another site may link to the tabs and do nothing else: any other
  request the browser marks as coming from another site gets `403`.
- No other page may frame skrá, and a page loads no script but skra's own
  (`Content-Security-Policy`).

## ⚙️ Configuration

No file is needed. To change a default, write `~/.config/skra/config.json`. An
unknown key is an error.

| Key | Default | Meaning |
| --- | --- | --- |
| `listen` | `127.0.0.1:7631` | `127.0.0.1` or `localhost`, on a port from 1 to 65535. Under socket activation the socket unit decides, and the `Host` check follows its port. |
| `cups_socket` | `/run/cups/cups.sock` | The CUPS socket. |
| `user` | `$USER` | The name sent to CUPS and recorded with every action. |
| `state_dir` | `~/.local/state/skra` | Where the action log, the token and the scans waiting to be saved live. Like the scan folder, it needs a file system with hard links: skra links the token into place on the first start. |
| `idle_exit` | `5m` | How long the service waits with no request before it exits. Ignored when it was not started by its socket. |
| `declared_queues` | none | Queue names that your system configuration owns. They show as read-only and cannot be removed or re-addressed here. |
| `cupsd_conf_managed` | `false` | Set it when `cupsd.conf` is managed elsewhere, and the debug switch turns off. |
| `scan_folder` | `~/Nextcloud/Documents/Scans` | Where a scan is saved when `scan_folders` is not set, as the one folder `Scans`. An absolute path, or one that starts with `~/`. skra creates it on the first save. |
| `scan_folders` | none | The folders a scan may be saved to, each as `{"name": "Scans", "path": "~/Nextcloud/Documents/Scans"}`. The first is the default. Names are unique and not empty, paths follow `scan_folder`'s rules, and a config may not set both keys. skra writes to no folder the config does not name. |
| `scanners` | none | Scanners to list before the ones the network announces, each as `{"name": "Brother", "url": "http://192.0.2.7/eSCL"}`: a name to show and the `http` or `https` address of its eSCL root. |
| `paperless` | none | Paperless to send scans to, as `{"url": "https://paperless.example", "token_file": "~/.config/skra/paperless-token"}`. `url` is `https` only. |

The token file holds the Paperless API token and has mode `0600`. Fill it once
with `install -m 0600 /dev/null ~/.config/skra/paperless-token && rbw get 'Paperless - API token' mboehme > ~/.config/skra/paperless-token`.
skrá refuses to start when it is missing, empty or open to others.

The presets are not in the config. They have their own file, `presets.json`,
in the same directory (see [Presets](#-presets)).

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
screenshots above come from it. `dev/harness/README.md` has the details.

### Checking the page script by hand

`web/static/skra.js` has no test suite and the repo has no JavaScript
toolchain, so these checks are run by a person. The first four and the sixth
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

## ⚠️ Known limits

- **Ink levels are the printer's own, when it answers.** When it does not,
  skra shows CUPS's copy, which CUPS reads only while it prints, and says when
  that was.
- **History is what CUPS keeps.** skra lists the completed jobs CUPS still
  remembers, up to 200. It keeps no archive of its own.
- **The CUPS log needs journal access.** Reading it runs `journalctl`, which
  your user may not be allowed to do, and the section then says so.
- **The log level needs your password.** CUPS never takes a configuration
  write over its socket from a user other than root on peer credentials
  alone (`scheduler/auth.c` in CUPS 2.4), so the switch asks for the login
  password each time. Only a member of CUPS's `SystemGroup` gets through, and
  after several wrong passwords the system may lock the account for a while.
  CUPS starts using the new level when it reloads, which waits for a job that
  is printing; the switch says so when that happens.
- **An edited address loses its user name and password.** CUPS never
  reports the user name and password in a printer's address, so the
  settings panel shows the address without them. A save that leaves the
  address alone keeps them. Any change to the address saves it without
  them, and that includes writing the scheme in another case, such as
  `IPP://`. Type them back in with the change.
- **Declarative systems.** On NixOS or another system that declares queues in
  its configuration, those queues come back after a rebuild. List them in
  `declared_queues` so skra shows them read-only.
- **Paperless gets a title, a type and a correspondent.** Tags, an archive
  serial number, custom fields and the owner are left to Paperless's own
  rules. A household paper that should belong to the household goes through
  a folder that Paperless consumes, not through the send. OCR in skrá is not
  part of this version.
- **A preset file that was broken by hand is not written over.** When
  `presets.json` is not valid JSON, or one key stands twice in one object,
  skrá shows what is wrong, and gives no presets and writes none until you
  fix it. After an edit by someone else, a save says the presets changed and
  asks for a reload.
- **Print presets are flat and the row has one 2-sided choice.** There are no
  folders for prints. The print row offers 2-sided on the long edge, so a
  preset that asks for the short edge gets that choice, with a note.
- **A preset never starts a job.** It fills the form. The scanner and the
  resolution stay as they are while a scan holds pages, because scan more adds
  pages from the same scanner at the same resolution.
- **The scan folder needs hard links.** A save writes each file under a
  hidden name and then links it to its own, so it never overwrites a file.
  FAT and exFAT, and some network mounts, cannot link, and a save there
  fails. Point `scan_folder` at a folder on a Linux file system.
- **Saving a picture takes memory.** A page saved as PNG, or turned and
  saved as JPEG, is decoded and encoded again: about 110 MB at 600 dpi on
  A4, and twice that on A3. A PDF and an unturned JPEG are copied as the
  scanner sent them and take next to nothing. After a save, the memory goes
  back to the system. The unit caps the service at 256 MB
  (`MemoryMax=256M`).

## 📄 License

The code is licensed under [AGPL-3.0-or-later](LICENSE).

