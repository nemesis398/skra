# 🖨️ What skrá does

- **Overview:** each printer with its state and ink levels, a test page button,
  and printing a PDF, JPEG, PNG or text file by dropping it on the page, with
  the sides, color, quality, paper, tray, paper type and number of copies the
  printer offers, or on hold. Pages can be picked (`1-3, 5`), put several on a
  sheet, and printed at actual size. Borderless stands there for the papers the
  printer can print without an edge. With Poppler installed, a dropped file
  first shows its sheets as they will come out, unless you tick print at once.
  The page updates itself over Server-Sent Events while it is visible.
- **Borderless cards:** a PDF whose pages are 210 × 99 mm, front and back in
  turn, prints without an edge on cut cards of 99 × 208.5 mm, a size that the
  printer itself prints only with a white border. The card goes through twice
  for each side, once from either end, and skrá hides the place where the two
  prints meet. A picture shows before each pass how the card has to lie.
  Offered for the Brother MFC-J6975DW, the one printer it was measured on, when
  Poppler is installed. See [Known limits](known-limits.md).
- **Queue:** hold, release, move to another printer and cancel your jobs.
  Canceling a job that is already printing asks first, and so does anything
  that destroys more than one job.
- **Printers:** find printers on the network and over USB, add one as a
  driverless queue or with a driver CUPS has, and remove one. A queue's
  settings cover description, location, address, paused or running, accepting
  jobs, sharing, default sides, color, quality and paper, and what to do when
  printing fails. A paper size the printer does not list, such as a gift card,
  can be added there under a name of your own. It then stands with the other
  papers in the print row and in presets. Maintenance commands the printer
  offers, such as cleaning the print heads, sit beside them.
- **CUPS log:** the last lines of the `cups.service` journal, with a switch for
  the log level (warn, info or debug). Changing the level asks for your login
  password, because CUPS takes a change of `cupsd.conf` from no other user
  than root without one.
- **Scan:** scan from the feeder or the glass, see each page, turn or drop
  it, scan more, and save the pages as one PDF or as a PNG or JPEG file per
  page into a folder, or send them to Paperless-ngx with a title, a document
  type and a correspondent. `copy` scans and prints in one step. See
  [Scan](scan.md).
- **Editing pages:** crop, straighten, mirror, reorder, split and black out.
  The scan itself stays as it came until you save. See
  [Editing pages](scan.md#%EF%B8%8F-editing-pages).
- **Presets and Settings:** a preset is a named set of scan or print options.
  Pick one on the Scan tab or in the print row, save the current options as a
  new one, and change, rename, move, copy, delete, export and import them in
  the Settings tab. See [Presets](scan.md#-presets).
- **ASN labels:** the next free archive serial number of Paperless, and a sheet
  of 189 labels with Data Matrix codes to print. See
  [ASN labels](scan.md#%EF%B8%8F-asn-labels).
- **History:** the finished jobs CUPS keeps, each with a reprint button.

Every action is recorded with the user who did it, in a SQLite file under the
state directory.
