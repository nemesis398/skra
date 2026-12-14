# Configuration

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
in the same directory (see [Presets](scan.md#-presets)).
