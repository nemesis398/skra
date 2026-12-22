# Known limits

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
- **Your own paper sizes live in the queue's PPD.** A queue that is removed
  and made anew loses them, and so does one that gets another driver. A queue
  without a PPD takes none. You can change them only while the queue is not
  printing, because CUPS starts the job that is printing again when the PPD
  changes, and remove one only when the queue has no unfinished jobs at all.
  A job that waits for a class of queues is not seen there.
  CUPS 3 will have no PPDs, so this will not work there in its present form.
- **Declarative systems.** On NixOS or another system that declares queues in
  its configuration, those queues come back after a rebuild. List them in
  `declared_queues` so skra shows them read-only.
- **Paperless gets a title, a type and a correspondent.** Tags, an archive
  serial number, custom fields and the owner are left to Paperless's own
  rules. A household paper that should belong to the household goes through
  a folder that Paperless consumes, not through the send.
- **A preset file that was broken by hand is not written over.** When
  `presets.json` is not valid JSON, or one key stands twice in one object,
  skrá shows what is wrong, and gives no presets and writes none until you
  fix it. After an edit by someone else, a save says the presets changed and
  asks for a reload.
- **A borderless print is enlarged.** The printer draws the page a little larger
  than the paper so that no white edge is left, about 2 % on a Brother
  MFC-J6975DW, and what lies at the edge falls off.
- **Borderless cards are made for one printer.** skrá offers them only where
  the enlarging and the feed were measured, so far the Brother MFC-J6975DW with
  cards of 99 × 208.5 mm in its bypass tray. The feed varies by about half a
  millimeter, so keep text a few millimeters from the edge. A card goes straight
  to the printer and not through CUPS: it stands in the history and not in the
  queue, and a pass that has begun is canceled at the printer. After 15 minutes
  without a card skrá calls it off itself. A pass that the printer kept while it
  was out of reach is forgotten when skrá restarts, so look at the printer's
  display then. Drawing one side takes about 600 MB of memory for a few seconds.
- **The preview is a drawing, not a proof.** It shows the pages, their order and
  their place on the sheet. Color, margins and the enlarging of a borderless
  print are up to the printer.
- **The edge of white paper is hard to see.** On a white lid the size
  `automatic` often finds nothing and leaves the page whole, the more so at
  100 dpi.
- **Text recognition makes mistakes.** `find numbers`, title suggestions and the
  text in a searchable PDF are as good as what Tesseract reads. Check a page
  yourself before you give it away.
- **Print presets are flat.** There are no folders for prints.
- **A preset never starts a job.** It fills the form. The scanner and the
  resolution stay as they are while a scan holds pages, because scan more adds
  pages from the same scanner at the same resolution.
- **The scan folder needs hard links.** A save writes each file under a
  hidden name and then links it to its own, so it never overwrites a file.
  FAT and exFAT, and some network mounts, cannot link, and a save there
  fails. Point `scan_folder` at a folder on a Linux file system.
- **Working on a picture takes memory.** A page that is cropped, turned,
  blacked out or saved as PNG is decoded and encoded again: about 110 MB at
  600 dpi on A4, and twice that on A3. skrá does this for one page at a time
  and gives the memory back afterwards. A PDF and a JPEG without edits are
  copied as the scanner sent them and take next to nothing. The programs
  that read text and codes and draw a PDF count as well. An A3 page in color
  at 600 dpi took 665 MB at its peak, measured with Tesseract on 2026-12-22,
  so the unit caps the service at 1 GB (`MemoryMax=1G`).
