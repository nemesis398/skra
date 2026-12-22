// SPDX-License-Identifier: AGPL-3.0-or-later

// Package presets keeps the scan and print presets in one file,
// presets.json, which a person may edit by hand.
//
// That file is theirs as much as skrá's. Whatever it holds that skrá does not
// know or cannot use stays in it through every write, a file that does not
// read is never written over, and neither is one that has changed since it
// was read.
package presets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// version is the version of the file that skrá writes.
const version = 1

const (
	dirMode  = 0o700
	fileMode = 0o600
)

// maxReads bounds how often Load reads a file that changes under it.
const maxReads = 5

const (
	// maxNesting is how deep objects and lists may nest in the file. The
	// folders at their deepest take 20 levels of it; the rest is room for
	// keys skrá does not know. Each level costs a copy and an indent of all
	// below it, so a small file of thousands of levels would take gigabytes.
	maxNesting = 32
	// maxSize is the biggest file, in bytes, that skrá reads or writes. 200
	// presets take less than a fifth of it.
	maxSize = 512 << 10
)

var (
	// ErrNotExist is the answer of Load when there is no file.
	ErrNotExist = fmt.Errorf("There is no presets.json: %w", fs.ErrNotExist)
	// ErrChanged is the refusal to write over a file that is not the one
	// that was read.
	ErrChanged = errors.New("The presets changed since you opened this. Reload and try again.")

	errFileSize   = fmt.Errorf("presets.json is bigger than %d KiB. Make it smaller by hand; skrá will not overwrite it.", maxSize>>10)
	errResultSize = fmt.Errorf("presets.json would get bigger than %d KiB, so nothing was written. Delete presets you no longer need or make the file smaller by hand, then try again.", maxSize>>10)
)

// SyntaxError is a file skrá cannot read without losing something: it is not
// JSON, its top is not an object, it is not UTF-8 text, it nests too deep, an
// object has one key twice, of which only one would be left after a write, or
// a key holds half a character, which would be written back as another one.
type SyntaxError struct {
	Line   int // the first line is 1
	Reason string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("presets.json is not valid at line %d: %s. Fix it by hand; skrá will not overwrite it.", e.Line, e.Reason)
}

// Tree is one of the two parts of the file.
type Tree int

const (
	Scan  Tree = iota // presets in folders
	Print             // a flat list
)

func (t Tree) String() string {
	if t == Print {
		return "print"
	}
	return "scan"
}

// Ref names a preset or a folder: the folders from the top down and then its
// own name. Without a path it is the top of the tree.
type Ref struct {
	Tree Tree
	Path []string
}

// String gives the path as it is shown and recorded, such as
// "scan ▸ Versicherungen ▸ Nordlicht Kasse". It is not for reading back, as a
// name in a hand-written file may hold the separator.
func (r Ref) String() string {
	return strings.Join(append([]string{r.Tree.String()}, r.Path...), " "+separator+" ")
}

// child is the entry of that name in r. Its path shares no memory with r's.
func (r Ref) child(name string) Ref {
	return Ref{Tree: r.Tree, Path: append(slices.Clone(r.Path), name)}
}

// notObject is the one key of a Values, or of the extra keys of a folder or
// the print list, that stands for a value in the file that is no object at
// all. It holds that value, which is written back as it was. The key is not
// valid UTF-8, so no file and no checked name can hold it.
const notObject = "\xff"

// Values are the own values of one preset or folder, unknown keys included.
// A key that holds null clears the field.
type Values map[string]json.RawMessage

// Folder is a folder of the scan tree. Load leaves none of the first three
// maps nil. Extra holds the unknown keys, and a known key whose value is not
// an object.
type Folder struct {
	Settings Values
	Presets  map[string]Values
	Folders  map[string]*Folder
	Extra    map[string]json.RawMessage
}

// File is the content of presets.json. Extra and PrintExtra hold what Extra
// does in a Folder. A version that is 0 or not a whole number is in Extra,
// and Version is 0.
type File struct {
	Version    int
	Scan       *Folder
	Print      map[string]Values
	Extra      map[string]json.RawMessage
	PrintExtra map[string]json.RawMessage
}

// top is the top folder of the scan tree, also for a File made without one.
func (f *File) top() *Folder {
	if f.Scan == nil {
		return &Folder{}
	}
	return f.Scan
}

// Stamp tells one state of the file from another. The zero Stamp stands for
// a file that is not there.
type Stamp struct {
	ModTime time.Time
	Size    int64
}

func stampOf(info fs.FileInfo) Stamp {
	return newStamp(info.ModTime().Unix(), int64(info.ModTime().Nanosecond()), info.Size())
}

// newStamp builds every Stamp but the zero one, so two of the same state are
// equal with ==.
func newStamp(sec, nsec, size int64) Stamp {
	return Stamp{ModTime: time.Unix(sec, nsec).UTC(), Size: size}
}

// noFile is the text of the zero Stamp.
const noFile = "none"

// String gives the stamp as a form carries it; ParseStamp reads it.
func (s Stamp) String() string {
	if s == (Stamp{}) {
		return noFile
	}
	return fmt.Sprintf("%d.%d.%d", s.ModTime.Unix(), s.ModTime.Nanosecond(), s.Size)
}

// ParseStamp reads what String gives and nothing else.
func ParseStamp(text string) (Stamp, error) {
	if text == noFile {
		return Stamp{}, nil
	}
	bad := fmt.Errorf("presets: %q is not a stamp", text)
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return Stamp{}, bad
	}
	var n [3]int64
	for i, p := range parts {
		var err error
		if n[i], err = strconv.ParseInt(p, 10, 64); err != nil {
			return Stamp{}, bad
		}
	}
	s := newStamp(n[0], n[1], n[2])
	if n[2] < 0 || s.String() != text {
		return Stamp{}, bad
	}
	return s, nil
}

// Load reads the file and the stamp of what it read. The error is
// ErrNotExist when there is no file and a *SyntaxError when skrá cannot read
// it; the stamp is then the zero one.
func Load(path string) (*File, Stamp, error) {
	data, s, err := read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Stamp{}, ErrNotExist
	}
	if err != nil {
		return nil, Stamp{}, fmt.Errorf("read the presets: %w", err)
	}
	f, err := parse(data)
	if err != nil {
		return nil, Stamp{}, err
	}
	return f, s, nil
}

// read returns the content of the file and its stamp. A file that changes
// while it is read is read again, so the two belong together.
func read(path string) ([]byte, Stamp, error) {
	// Opening a pipe would wait for a writer, so look before opening.
	info, err := os.Stat(path)
	if err != nil {
		return nil, Stamp{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, Stamp{}, fmt.Errorf("%s is not a file", path)
	}
	for range maxReads {
		data, before, after, err := readOnce(path)
		if err != nil {
			return nil, Stamp{}, err
		}
		if len(data) > maxSize {
			return nil, Stamp{}, errFileSize
		}
		if before == after && after.Size == int64(len(data)) {
			return data, after, nil
		}
	}
	return nil, Stamp{}, fmt.Errorf("%s keeps changing", path)
}

// readOnce reads no more than one byte over maxSize, whatever size the file
// reports: that size may be wrong, or old by the time of the read.
func readOnce(path string) (data []byte, before, after Stamp, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, Stamp{}, Stamp{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, Stamp{}, Stamp{}, err
	}
	before = stampOf(info)
	if data, err = io.ReadAll(io.LimitReader(f, maxSize+1)); err != nil {
		return nil, Stamp{}, Stamp{}, err
	}
	if info, err = f.Stat(); err != nil {
		return nil, Stamp{}, Stamp{}, err
	}
	return data, before, stampOf(info), nil
}

// Init writes the built-in presets when there is no file, and the directory
// for it when that is missing. A file that is there stays as it is, whatever
// it holds. Old temporary files this process's writer left in the directory
// are removed; a failure there does not stop Init.
func Init(path string) error {
	sweepTemps(filepath.Dir(path))
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("look for the presets: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("make the directory for the presets: %w", err)
	}
	_, err := Write(path, builtins(), Stamp{})
	if errors.Is(err, ErrChanged) {
		return nil // another Init or a person was first
	}
	return err
}

// sweepTemps removes the regular temporary files of Write that are older than
// an hour and belong to this user. A directory of that name, a link and a
// file of another user stay, and an error looking or removing is ignored.
func sweepTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	uid := os.Getuid()
	now := time.Now()
	for _, e := range entries {
		if ok, err := filepath.Match(".presets-*.tmp", e.Name()); err != nil || !ok {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if now.Sub(info.ModTime()) <= time.Hour {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
			continue
		}
		_ = os.Remove(path)
	}
}

// builtins are the presets skrá starts with.
func builtins() *File {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	return &File{
		Version: version,
		Scan: &Folder{Presets: map[string]Values{
			"Paperwork":     {"source": raw(`"feeder-duplex"`), "color": raw(`"gray"`), "resolution": raw(`300`), "format": raw(`"pdf"`)},
			"Text document": {"source": raw(`"glass"`), "color": raw(`"gray"`), "resolution": raw(`300`), "format": raw(`"pdf"`)},
			"Photo":         {"source": raw(`"glass"`), "color": raw(`"color"`), "resolution": raw(`600`), "format": raw(`"jpeg"`)},
		}},
		Print: map[string]Values{
			"Draft":           {"quality": raw(`"draft"`), "color": raw(`"monochrome"`)},
			"Both sides gray": {"sides": raw(`"two-sided-long-edge"`), "color": raw(`"monochrome"`)},
		},
	}
}

// writing lets one Write run at a time, so of two with the same stamp the
// second finds the file changed.
var writing sync.Mutex

// beforeSwap runs when the new file is written but not yet in place. It is a
// variable only so a test can change the old one at that moment.
var beforeSwap = func() {}

// Write puts f into the file and returns the stamp of what it wrote. read is
// the stamp of the file f came from, or the zero one to write a file that is
// not there yet. The answer is ErrChanged, and nothing is written, when the
// file no longer has that stamp; a file that does not read is refused even
// with its own stamp, and so is one without write permission.
//
// The new content is written whole to a hidden temporary file beside the old
// one, which it then replaces. When path is a link, the file it leads to is
// replaced and the link stays.
//
// The file is looked at once more right before it is replaced. No call does
// both at once, so an edit saved in the few microseconds between the two
// would be lost. A file that is new is linked to its name, which fails when
// the name is taken, so there is no such gap there.
func Write(path string, f *File, read Stamp) (Stamp, error) {
	data, err := f.MarshalJSON()
	if err != nil {
		return Stamp{}, err
	}
	data = append(data, '\n')
	// What Load would refuse must not get into the file. The indent can make
	// the content many times bigger than the file it came from.
	if len(data) > maxSize {
		return Stamp{}, errResultSize
	}
	if _, err := parse(data); err != nil {
		return Stamp{}, fmt.Errorf("presets: the new content does not read back: %w", err)
	}

	writing.Lock()
	defer writing.Unlock()
	target, err := unchanged(path, read)
	if err != nil {
		return Stamp{}, err
	}
	if read != (Stamp{}) {
		if err := writable(target); err != nil {
			return Stamp{}, err
		}
	}

	tmp, s, err := writeTemp(filepath.Dir(target), data)
	if err != nil {
		return Stamp{}, fmt.Errorf("write the presets: %w", err)
	}
	// After a rename the name is gone and there is nothing to remove.
	defer os.Remove(tmp)
	beforeSwap()

	if read == (Stamp{}) {
		if err := os.Link(tmp, target); errors.Is(err, fs.ErrExist) {
			return Stamp{}, ErrChanged
		} else if err != nil {
			return Stamp{}, fmt.Errorf("write the presets: %w", err)
		}
		return s, nil
	}
	if now, err := unchanged(path, read); err != nil {
		return Stamp{}, err
	} else if now != target {
		return Stamp{}, ErrChanged
	}
	if err := os.Rename(tmp, target); err != nil {
		return Stamp{}, fmt.Errorf("write the presets: %w", err)
	}
	return s, nil
}

// unchanged returns the file that path leads to, or ErrChanged when its stamp
// is not read.
func unchanged(path string, read Stamp) (target string, err error) {
	if target, err = follow(path); err != nil {
		return "", fmt.Errorf("look at the presets: %w", err)
	}
	var now Stamp
	info, err := os.Stat(target)
	switch {
	case err == nil:
		now = stampOf(info)
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("look at the presets: %w", err)
	}
	if now != read {
		return "", ErrChanged
	}
	return target, nil
}

// follow returns the file a link leads to, and any other path as it is. A
// link that leads nowhere is an error: its file may be on a disk that is not
// there now, and a new one in its place would hide it.
func follow(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return path, nil
	}
	return filepath.EvalSymlinks(path)
}

// writable refuses a file that does not read or that skrá has no permission
// to write. The rename would replace either.
func writable(target string) error {
	if _, _, err := Load(target); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("write the presets: %w", err)
	}
	return f.Close()
}

// writeTemp writes data to a new file in dir and returns its path and stamp.
// On an error it leaves no file.
func writeTemp(dir string, data []byte) (path string, s Stamp, err error) {
	// CreateTemp makes the file 0600 and never reuses a name.
	f, err := os.CreateTemp(dir, ".presets-*.tmp")
	if err != nil {
		return "", Stamp{}, err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(fileMode) // the umask may have taken more away
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		var info fs.FileInfo
		if info, err = f.Stat(); err == nil {
			s = stampOf(info)
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", Stamp{}, err
	}
	return f.Name(), s, nil
}

// MarshalJSON writes the file with two spaces of indent and its keys sorted.
// Keys inside an unknown value keep their order. It is an error when
// something would take the place of a value that Load could only keep.
func (f *File) MarshalJSON() ([]byte, error) {
	out := object{keys: maps.Clone(f.Extra)}
	if _, ok := f.Extra["version"]; !ok || f.Version != 0 {
		v := f.Version
		if v == 0 {
			v = version
		}
		out.put("version", []byte(strconv.Itoa(v)), false)
	}
	scan, err := f.top().encode()
	if err != nil {
		return nil, err
	}
	out.put("scan", scan, false)
	list := object{keys: maps.Clone(f.PrintExtra)}
	list.putPresets(f.Print)
	out.put("print", list.encoded(), false)
	out.fail(list.err)
	return out.indented()
}

// MarshalJSON writes the folder as File's does the file.
func (d *Folder) MarshalJSON() ([]byte, error) {
	data, err := d.encode()
	if err != nil {
		return nil, err
	}
	return indent(data)
}

func (d *Folder) encode() ([]byte, error) {
	out := object{keys: maps.Clone(d.Extra)}
	settings := object{keys: d.Settings}
	out.put("settings", settings.encoded(), len(d.Settings) == 0)
	out.fail(settings.err)
	out.putPresets(d.Presets)
	folders := object{}
	for name, sub := range d.Folders {
		data, err := sub.encode()
		out.fail(err)
		folders.put(name, data, false)
	}
	out.put("folders", folders.encoded(), len(d.Folders) == 0)
	out.fail(folders.err)
	return out.encoded(), out.err
}

// object collects the keys of a JSON object to write, and the first error.
type object struct {
	keys map[string]json.RawMessage
	err  error
}

func (o *object) fail(err error) {
	if o.err == nil {
		o.err = err
	}
}

// put sets a key. A value Load kept under that key, or in place of the whole
// object, stays when the new one is empty, and is an error when it is not.
func (o *object) put(key string, value json.RawMessage, empty bool) {
	_, kept := o.keys[key]
	if _, whole := o.keys[notObject]; whole {
		kept = true
	}
	switch {
	case kept && empty:
	case kept:
		o.fail(fmt.Errorf("presets.json holds something under %q that skrá cannot read. Fix it by hand; skrá will not overwrite it.", key))
	default:
		if o.keys == nil {
			o.keys = map[string]json.RawMessage{}
		}
		o.keys[key] = value
	}
}

func (o *object) putPresets(m map[string]Values) {
	presets := object{}
	for name, v := range m {
		one := object{keys: v}
		presets.put(name, one.encoded(), false)
		presets.fail(one.err)
	}
	o.put("presets", presets.encoded(), len(m) == 0)
	o.fail(presets.err)
}

// encoded writes the object with its keys sorted. Nothing in a value is
// escaped or rounded on the way.
func (o *object) encoded() []byte {
	if raw, ok := o.keys[notObject]; ok {
		if len(o.keys) > 1 {
			o.fail(errors.New("presets.json holds something that is not an object where skrá would write one. Fix it by hand; skrá will not overwrite it."))
		}
		return raw
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, k := range slices.Sorted(maps.Keys(o.keys)) {
		if i > 0 {
			b.WriteByte(',')
		}
		if !utf8.ValidString(k) {
			o.fail(fmt.Errorf("presets: the key %q is not UTF-8 text", k))
		}
		if !json.Valid(o.keys[k]) && o.err == nil {
			o.fail(fmt.Errorf("presets: the value of %q is not JSON", k))
		}
		o.fail(enc.Encode(k))
		b.WriteByte(':')
		b.Write(o.keys[k])
	}
	b.WriteByte('}')
	return b.Bytes()
}

func (o *object) indented() ([]byte, error) {
	data := o.encoded()
	if o.err != nil {
		return nil, o.err
	}
	return indent(data)
}

func indent(data []byte) ([]byte, error) {
	var b bytes.Buffer
	if err := json.Indent(&b, data, "", "  "); err != nil {
		return nil, fmt.Errorf("presets: %w", err)
	}
	return b.Bytes(), nil
}

// UnmarshalJSON reads the file as Load does.
func (f *File) UnmarshalJSON(data []byte) error {
	got, err := parse(data)
	if err != nil {
		return err
	}
	*f = *got
	return nil
}

// UnmarshalJSON reads a folder as Load does.
func (d *Folder) UnmarshalJSON(data []byte) error {
	p := parser{data: data}
	if err := p.valid(); err != nil {
		return err
	}
	got, err := p.folder(member{raw: data})
	if err != nil {
		return err
	}
	*d = *got
	return nil
}

// parser reads one document. It splits each object it knows the shape of
// into its members and leaves every other value as the bytes it found.
type parser struct{ data []byte }

// member is the value of a key, and where in the document it starts.
type member struct {
	raw json.RawMessage
	at  int
}

func parse(data []byte) (*File, error) {
	p := parser{data: data}
	if err := p.valid(); err != nil {
		return nil, err
	}
	top, ok, err := p.object(member{raw: data})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, p.fail(p.start(), "the top is not an object")
	}

	f := &File{Version: version, Print: map[string]Values{}}
	scan, hasScan := top["scan"]
	if !hasScan {
		scan.raw = json.RawMessage(`{}`)
	}
	if f.Scan, err = p.folder(scan); err != nil {
		return nil, err
	}
	delete(top, "scan")

	if list, ok := top["print"]; ok {
		keys, ok, err := p.object(list)
		if err != nil {
			return nil, err
		}
		if !ok {
			keys = map[string]member{notObject: list}
		}
		if f.Print, err = p.presets(keys); err != nil {
			return nil, err
		}
		f.PrintExtra = extra(keys)
		delete(top, "print")
	}

	if v, ok := top["version"]; ok {
		f.Version = 0
		if n, err := strconv.Atoi(string(v.raw)); err == nil && n != 0 {
			f.Version = n
			delete(top, "version")
		}
	}
	f.Extra = extra(top)
	return f, nil
}

// folder reads a folder and everything in it.
func (p parser) folder(m member) (*Folder, error) {
	d := &Folder{Settings: Values{}, Folders: map[string]*Folder{}}
	keys, ok, err := p.object(m)
	if err != nil {
		return nil, err
	}
	if !ok {
		keys = map[string]member{notObject: m}
	}
	if d.Presets, err = p.presets(keys); err != nil {
		return nil, err
	}
	if settings, ok := keys["settings"]; ok {
		v, ok, err := p.object(settings)
		if err != nil {
			return nil, err
		}
		if ok {
			d.Settings = values(v)
			delete(keys, "settings")
		}
	}
	if folders, ok := keys["folders"]; ok {
		subs, ok, err := p.object(folders)
		if err != nil {
			return nil, err
		}
		if ok {
			for name, sub := range subs {
				if d.Folders[name], err = p.folder(sub); err != nil {
					return nil, err
				}
			}
			delete(keys, "folders")
		}
	}
	d.Extra = extra(keys)
	return d, nil
}

// presets takes the key "presets" out of keys and reads it. A value that is
// no object stays in keys.
func (p parser) presets(keys map[string]member) (map[string]Values, error) {
	out := map[string]Values{}
	m, ok := keys["presets"]
	if !ok {
		return out, nil
	}
	list, ok, err := p.object(m)
	if err != nil || !ok {
		return out, err
	}
	for name, one := range list {
		v, ok, err := p.object(one)
		if err != nil {
			return nil, err
		}
		if !ok {
			v = map[string]member{notObject: one}
		}
		out[name] = values(v)
	}
	delete(keys, "presets")
	return out, nil
}

func values(m map[string]member) Values {
	v := make(Values, len(m))
	for k, one := range m {
		v[k] = one.raw
	}
	return v
}

// extra is what is left of the keys of an object, or nil when nothing is.
func extra(m map[string]member) map[string]json.RawMessage {
	if len(m) == 0 {
		return nil
	}
	return values(m)
}

// object splits a value into its members; ok is false when it is not an
// object. A key that comes twice is an error, as a map keeps only one, and so
// is one with half a character, as decoding puts another in its place.
func (p parser) object(m member) (out map[string]member, ok bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(m.raw))
	// A number in the place of an object may be too big for a float64.
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false, err
	}
	out = map[string]member{}
	for dec.More() {
		before := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return nil, false, err
		}
		key, _ := tok.(string)
		keyEnd := m.at + int(dec.InputOffset())
		if written := m.raw[before:dec.InputOffset()]; halfCharacter(written) {
			written = written[bytes.IndexByte(written, '"'):]
			return nil, false, p.fail(keyEnd, fmt.Sprintf("the key %s holds half a character, a \\u escape without its other half", written))
		}
		if _, twice := out[key]; twice {
			return nil, false, p.fail(keyEnd, fmt.Sprintf("%q comes twice in one object", key))
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false, err
		}
		out[key] = member{raw: raw, at: m.at + int(dec.InputOffset()) - len(raw)}
	}
	return out, true, nil
}

// halfCharacter reports whether a valid JSON text holds the escape of one
// half of a surrogate pair, such as \ud83d, without the other half.
func halfCharacter(text []byte) bool {
	// unit reads the \uXXXX at the start of b.
	unit := func(b []byte) (rune, bool) {
		if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(string(b[2:6]), 16, 16)
		return rune(n), err == nil
	}
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			continue
		}
		first, ok := unit(text[i:])
		if !ok {
			i++ // a short escape, such as \\ or \"
			continue
		}
		i += 5
		if !utf16.IsSurrogate(first) {
			continue
		}
		second, _ := unit(text[i+1:])
		if utf16.DecodeRune(first, second) == utf8.RuneError {
			return true
		}
		i += 6
	}
	return false
}

// valid checks that the document is one JSON value in UTF-8. Only then do
// the other methods get to see it.
func (p parser) valid() error {
	if len(bytes.TrimSpace(p.data)) == 0 {
		return p.fail(0, "the file is empty")
	}
	// encoding/json would put a replacement character in the place of a
	// broken one, and a name would come back changed.
	for i := 0; i < len(p.data); {
		r, size := utf8.DecodeRune(p.data[i:])
		if r == utf8.RuneError && size == 1 {
			return p.fail(i, "the text is not UTF-8")
		}
		i += size
	}
	var all json.RawMessage
	err := json.Unmarshal(p.data, &all)
	if err == nil {
		return p.nesting()
	}
	at := p.start()
	if syn, ok := errors.AsType[*json.SyntaxError](err); ok {
		// The offset counts the byte that is wrong. At the end of the file
		// the last line that says something is the one to look at.
		at = min(int(syn.Offset)-1, len(bytes.TrimRight(p.data, " \t\r\n")))
	}
	return p.fail(at, strings.TrimPrefix(err.Error(), "json: "))
}

// nesting refuses a document, valid by now, that nests too deep.
func (p parser) nesting() error {
	depth, text := 0, false
	for i := 0; i < len(p.data); i++ {
		switch c := p.data[i]; {
		case text && c == '\\':
			i++ // what is escaped ends no text
		case c == '"':
			text = !text
		case text:
		case c == '{' || c == '[':
			if depth++; depth > maxNesting {
				return p.fail(i, fmt.Sprintf("it nests deeper than %d levels", maxNesting))
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return nil
}

// start is where the document begins after blank space.
func (p parser) start() int {
	return len(p.data) - len(bytes.TrimLeft(p.data, " \t\r\n"))
}

// fail is the error at an offset into the document.
func (p parser) fail(at int, reason string) *SyntaxError {
	at = max(0, min(at, len(p.data)))
	return &SyntaxError{Line: 1 + bytes.Count(p.data[:at], []byte("\n")), Reason: reason}
}
