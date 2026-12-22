# Scan and presets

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
resolution. When no scanner answers in time, the page asks once more after a
few seconds, because a sleeping scanner often misses the first call.

With the paper size `automatic`, skrá scans the whole glass, looks for the
edge of the sheet, and straightens and crops the page to it. When it is not
sure, it leaves the page whole and says so. Lay the sheet into the corner of the
glass: of white paper on the white lid only a thin line of shadow shows, and
skrá looks for it there. A dark sheet behind the paper helps only when it covers
the whole glass.

The pages of a PDF join a scan with `add a PDF`, or by dropping one or more
files on the pages. Each page is drawn as a picture, so its text layer is lost,
and the page says so. A scan holds at most 200 pages. This needs Poppler.

`copy` scans and prints at once, with the print preset picked beside it: whole
pages, with nothing cropped or left out, and the scan is discarded once CUPS
has the job. `print this scan` prints a finished scan the way you edited it and
keeps it.

The save row shows the full path before anything is written, and it follows
the title as you type, for example
`~/Nextcloud/Documents/Scans/2026-11-14 Krankenkasse Beitragsbescheid.pdf`.
An empty title becomes the time of day. A save never overwrites a file: when
the name is taken, it adds ` (2)`. The saved files are mode `0600`. A list above
the path picks one of the folders in `scan_folders`, and the page remembers the
last pick. `another folder …` opens a picker for any folder below the
`folder_roots` of the config. It follows no link out of them and shows no hidden
folders.

With Tesseract installed, a button beside the title suggests one from the first
page: a date, a sender and a subject, as far as it finds them. The numbers
skrá would black out are left out, and nothing leaves the machine. With
`title_ai` in the config, a language model suggests instead, and the button
names the host the text goes to. It gets the text, without those numbers, and
never the picture.

With Tesseract installed, a PDF saved into a folder offers `searchable text`.
skrá reads each page as it is shown, with its black boxes, and puts the words
into the PDF as invisible text, so the file can be searched. A page whose
reading fails is saved without text, and the answer names the page. A PDF sent
to Paperless never carries this text, as Paperless reads the pages itself.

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

## ✂️ Editing pages

skrá keeps each page as the scanner sent it and stores your edits beside it.
They are applied when you save, send or print, so each can be taken back until
then. Only a page you drop is gone. A page without edits goes into the PDF byte
for byte.

- **Turn, mirror, reorder.** Drag a page to move it, or use the arrows in the
  large view.
- **Crop and straighten.** `crop` in the large view shows a frame with handles,
  and the angle turns the page in steps of 0.1 degrees. `find the edge` looks
  for the sheet again, and `whole page` removes both.
- **Split.** An A3 page becomes two pages, or a folded sheet its four pages in
  reading order.
- **Turn upright.** Tesseract finds the direction of the text. A preset can do
  this with every scan, or turn every A3 page by a fixed angle, which needs no
  Tesseract.
- **Black out.** `black out` in the large view draws boxes. The saved file has
  black pixels there and holds no other picture of the page. Sending such a page
  to Paperless asks first, because an archive usually wants the whole text.
- **Find numbers.** With Tesseract, `find numbers` suggests boxes over an IBAN, a
  German tax ID or a German health insurance number whose check digits are
  right. Nothing is black until you take a suggestion. It cannot find a number
  that Tesseract misreads, so look at the page yourself.
- **Leave out.** A page marked `leave out` stays in sight and is not saved. skrá
  marks blank pages this way, and `keep it` brings one back. The row `blank
  pages` in the scan form turns that on and off; it starts on for both sides.
  When a page is found blank only after you pressed save or send, skrá names it
  and asks first.

## 📚 Several documents in one scan

`new document` on a page starts a new document there. skrá sets the mark itself
at a page with an ASN sticker and at a separator sheet, when `ZXingReader` is
installed. A save to a folder then writes one file for each document, named by a
pattern of `{title}`, `{date}`, `{n}` and `{asn}`. `as one file` ignores the
marks. Paperless does its own splitting at stickers and separator sheets, and
does not see the marks you set by hand.

A separator sheet is marked `separator, not saved`: no file has it, `as one
file` included, and the answer of the save counts the sheets left out. A scan of
nothing but separator sheets is saved as it is. `keep it` makes the sheet an
ordinary page that splits nothing, and `leave out` removes it without a split. A
send takes the sheets along, because Paperless splits at them and then drops
them. It does so with a sheet you kept too, so skrá asks before it sends one.

Before a send, skrá shows the ASN it read on each page. It says when a page has a
code it cannot read, and when Paperless has a document with that number already.
Afterwards the page shows what Paperless made of the scan: each document with
its number, its pages and a link.

## 🏷️ ASN labels

With `asn_range` in the config, the Settings tab shows the next free number for
a sticker by hand, and makes a PDF of the next 189 labels for a sheet of Avery
L4731REV, each with a Data Matrix code that Paperless reads. Print it at actual
size, never at "fit to page". skrá remembers the last number it made a label
for. The next sheet starts at the next free number, so a number you write by
hand is used twice unless you file its paper in Paperless before you make that
sheet. Two instances that share a range would hand out the same numbers, so give
the range to one of them and set `asn_elsewhere` on the other.

## 🎛️ Presets

A preset is a name for a set of options, so that a habit takes one pick
instead of five. There are two kinds. A scan preset holds a scanner, source,
what happens to blank pages, color mode, resolution, paper size, turning, file
format, where to save, a folder, a title, the name pattern for several
documents, whether a PDF gets searchable text, and for Paperless a document
type and a correspondent. A print preset holds a printer, sides, color,
quality, paper size, tray, paper type, borderless, the pages, pages per sheet,
scaling, a number of copies, and whether the job is held. A preset need not set every field. A field it leaves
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
the row says so. A preset that asks for searchable text where Tesseract is not
installed gives a note, and the rest of the preset still applies. A preset
never prints and never scans: it fills the form and you press the button. The
page starts at no preset on every visit and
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
