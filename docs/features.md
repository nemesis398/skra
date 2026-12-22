# 🖨️ What skrá does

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
  printing fails. A paper size the printer does not list, such as a gift card,
  can be added there under a name of your own. It then stands with the other
  papers in the print row and in presets. Maintenance commands the printer offers, such as cleaning
  the print heads, sit beside them.
- **CUPS log:** the last lines of the `cups.service` journal, with a switch for
  the log level (warn, info or debug). Changing the level asks for your login
  password, because CUPS takes a change of `cupsd.conf` from no other user
  than root without one.
- **Scan:** scan from the feeder or the glass, see each page, turn or drop
  it, scan more, and save the pages as one PDF or as a PNG or JPEG file per
  page into a folder picked from the config, or send them to Paperless-ngx
  with a title, a document type and a correspondent. See [Scan](scan.md).
- **Presets and Settings:** a preset is a named set of scan or print options.
  Pick one on the Scan tab or in the print row, save the current options as a
  new one, and change, rename, move, copy, delete, export and import them in
  the Settings tab. See [Presets](scan.md#-presets).
- **History:** the finished jobs CUPS keeps, each with a reprint button.

Every action is recorded with the user who did it, in a SQLite file under the
state directory.
