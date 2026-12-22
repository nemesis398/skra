# Configuration

## ⚙️ Configuration

No file is needed. To change a default, write `~/.config/skra/config.json`. An
unknown key is an error.

| Key | Default | Meaning |
| --- | --- | --- |
| `listen` | `127.0.0.1:7631` | `127.0.0.1` or `localhost`, on a port from 1 to 65535. Under socket activation the socket unit decides, and the `Host` check follows its port. |
| `cups_socket` | `/run/cups/cups.sock` | The CUPS socket. |
| `user` | `$USER` | The name sent to CUPS and recorded with every action. |
| `state_dir` | `~/.local/state/skra` | Where the action log, the token and the scans waiting to be saved live. Like the scan folder, it needs a file system with hard links: skra links the token into place on the first start. One skra at a time uses it; a second one refuses to start. |
| `idle_exit` | `5m` | How long the service waits with no request before it exits. Ignored when it was not started by its socket. |
| `declared_queues` | none | Queue names that your system configuration owns. They show as read-only and cannot be removed or re-addressed here. |
| `cupsd_conf_managed` | `false` | Set it when `cupsd.conf` is managed elsewhere, and the debug switch turns off. |
| `scan_folder` | `~/Nextcloud/Documents/Scans` | Where a scan is saved when `scan_folders` is not set, as the one folder `Scans`. An absolute path, or one that starts with `~/`. skra creates it on the first save. |
| `scan_folders` | none | The folders a scan may be saved to, each as `{"name": "Scans", "path": "~/Nextcloud/Documents/Scans"}`. The first is the default. Names are unique and not empty, paths follow `scan_folder`'s rules, and a config may not set both keys. skra writes to no other folder, except below `folder_roots`. |
| `folder_roots` | `Home` at `~/` | Where the picker `another folder …` may go, each as `{"name": "Home", "path": "~/"}`. A scan can be saved to any folder below them that is not hidden. An empty list turns the picker off. |
| `scanners` | none | Scanners to list before the ones the network announces, each as `{"name": "Brother", "url": "http://192.0.2.7/eSCL"}`: a name to show and the `http` or `https` address of its eSCL root. |
| `paperless` | none | Paperless to send scans to, as `{"url": "https://paperless.example", "token_file": "~/.config/skra/paperless-token"}`. `url` is `https` only. |
| `asn_range` | none | The archive serial numbers this skra prints labels for, as `{"from": 1, "to": 9999, "printed": 189}`. `printed` is the last number you had printed before skra kept count, and may be left out. The range holds at least 189 numbers, one sheet; numbers at its end that do not fill a sheet stay unused. Without the key there is no label section. |
| `asn_elsewhere` | `false` | Set it when another skra prints the labels for this Paperless. The Settings tab then says so. |
| `title_ai` | none | A language model that suggests titles, as `{"url": "https://api.example/v1", "model": "small", "token_file": "~/.config/skra/title-token"}`. `url` speaks the OpenAI chat API and is `https`, or `http` to this machine. `token_file` may be left out. |

The token file holds the Paperless API token and has mode `0600`. Fill it once
with `install -m 0600 /dev/null ~/.config/skra/paperless-token && cat > ~/.config/skra/paperless-token`, then paste the token, press Enter and Ctrl+D.
skrá refuses to start when it is missing, empty or open to others. The file of
`title_ai` follows the same rules.

The presets are not in the config. They have their own file, `presets.json`,
in the same directory (see [Presets](scan.md#-presets)).

## 🧰 Helper programs

skrá looks for these in the `PATH` of its service. None is required, and the page
hides or explains what needs a program that is missing.

| Program | From | For |
| --- | --- | --- |
| `tesseract` | Tesseract, with the data `deu`, `eng` and, for the direction of a page, `osd` | turning pages upright, title suggestions, finding numbers, searchable PDFs |
| `ZXingReader` | the examples of zxing-cpp (`-DZXING_EXAMPLES=ON`) | ASN stickers and separator sheets |
| `pdftoppm`, `pdfinfo` | Poppler | the preview before printing, and adding pages from a PDF |

They run only while a page is read, without a shell, no more than two at once,
and each is stopped after a minute.
