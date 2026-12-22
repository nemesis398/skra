# skrá

[![License: AGPL-3.0-or-later](https://img.shields.io/badge/license-AGPL--3.0--or--later-cba6f7?style=flat-square&labelColor=313244)](LICENSE)

One page for printing and scanning on a Linux laptop, in place of the CUPS web interface.

![The overview: a file to print with a preset picked, the printer with its ink, the queue and the last prints](docs/overview.webp)

## 🧭 Why I built it

I wanted one nice page for printing and scanning on my laptop, so I built
one in place of the CUPS web interface. It runs as my own user and listens on
`127.0.0.1` only. It sleeps when nobody uses it: systemd starts it on the
first request, and it exits after five idle minutes.

## 🖨️ What it does

- Shows each printer with live ink levels and its trays, and prints a file you
  drop on the page, after a preview of its sheets.
- Manages the whole queue: hold, release, move to another printer, cancel.
  It asks first before it cancels a job that is printing, or more than one job.
- Adds printers with or without a driver, and changes their settings.
- Scans from the feeder or the glass into one PDF, or a PNG or JPEG per page.
- Edits the pages before the save: turn, crop, straighten, reorder, split an A3
  page and black out what nobody should read.
- Sends a scan straight to Paperless-ngx, and shows what became of it.
- Keeps presets: pick one, and all the scan or print options are set.
- Reads the CUPS log and lists the finished jobs, each with a reprint button.
- Records every action with the user who did it, in a SQLite file under the
  state directory.

The page updates itself over Server-Sent Events while it is visible, and
nothing runs while no page is open except the idle timer. To try it without a
printer or a scanner, `make dev` starts it against a container with a virtual
printer and a fake scanner, which is where the pictures here come from. See
[Development](docs/development.md).

## 🖼️ More pictures

| | |
| --- | --- |
| ![The printers tab with a queue's settings open](docs/printers.webp) | ![The scan tab: two letters from the fake scanner, parted by a separator sheet and ready to save as two searchable PDFs](docs/scan.webp) |
| The printers tab, with the settings of a queue open. | The scan tab: two letters parted by a separator sheet, ready to save as two searchable PDFs. |

![The settings tab: a scan preset open, with what it sets itself and what it takes over from its folder](docs/settings.webp)

The settings tab, with a scan preset open.

## 📦 Install

You need Go, a running CUPS 2.4 and a systemd user session. Three helper
programs are optional: Tesseract, ZXing's `ZXingReader` and Poppler. Without
one of them, only the features that need it are missing. See
[Helper programs](docs/configuration.md#-helper-programs).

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

No config file is needed. To change a default, see
[Configuration](docs/configuration.md).

To remove it, run `systemctl --user disable --now skra.socket skra.service`
and delete the three files.

## 📚 More

- [What skrá does](docs/features.md), in full.
- [Scan and presets](docs/scan.md): the Scan tab, Paperless, and the preset trees.
- [CUPS rights](docs/cups-rights.md): what skrá may do, and how it guards its port.
- [Configuration](docs/configuration.md): every key of `config.json`.
- [Development](docs/development.md): the harness, the checks by hand, and the budgets.
- [Known limits](docs/known-limits.md)

## 📄 License

The code is licensed under [AGPL-3.0-or-later](LICENSE).
