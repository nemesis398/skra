// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nemesis398/skra/internal/folders"
	"github.com/nemesis398/skra/internal/scan"
)

const (
	noRootsText    = "The folder picker is off: skrá has no folder root in its config."
	folderGoneText = "That folder is gone. Pick another folder."
	folderBadText  = "That folder cannot be used. Pick another folder."
)

// errNoFolder is the refusal of a desk that has no scan folder at all.
var errNoFolder = errors.New(noFolderText)

// pickedFolder is a folder a save or a preset names: its absolute path as the
// person picked it, and whether it was picked inside a folder root and so is
// opened through the tree. A folder of the config is not: its owner chose it,
// so it may be a link to anywhere.
type pickedFolder struct {
	path   string
	inRoot bool
}

// expandPath turns a leading ~/ into the home folder. A relative path or a
// missing home comes back as it is, and is refused by the caller.
func expandPath(raw string) string {
	if raw == "~" || raw == "~/" {
		home := os.Getenv("HOME")
		if home == "" {
			return ""
		}
		return filepath.Clean(home)
	}
	if rest, ok := strings.CutPrefix(raw, "~/"); ok {
		home := os.Getenv("HOME")
		if home == "" {
			return ""
		}
		return filepath.Join(home, rest)
	}
	return raw
}

// folderParam is an absolute path as the page and a preset name it: with ~/
// for the home folder and its descendants. The home folder itself is "~/".
func folderParam(abs string) string {
	abs = filepath.Clean(abs)
	home := os.Getenv("HOME")
	if home == "" {
		return abs
	}
	home = filepath.Clean(home)
	if abs == home {
		return "~/"
	}
	if home != "/" {
		if rest, ok := strings.CutPrefix(abs, home+string(filepath.Separator)); ok {
			return "~/" + rest
		}
	}
	return abs
}

// folderError turns an error of the folders package into the sentence the
// page shows. A path outside is the package's own sentence, a folder that is
// gone says so, and anything else does not show the Go error behind it.
func folderError(err error) error {
	switch {
	case errors.Is(err, folders.ErrOutside):
		return err
	case errors.Is(err, fs.ErrNotExist):
		return errors.New(folderGoneText)
	}
	return errors.New(folderBadText)
}

// markFolder says in the X-Skra-Folder header that a refusal is about the
// folder asked for. The page then holds the save until a person picks another
// one; no other refusal says anything about the folder.
func markFolder(w http.ResponseWriter) { w.Header().Set("X-Skra-Folder", "gone") }

// folderRefused answers a save or name request whose folder pickPath or
// openPickedFolder refused.
func folderRefused(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if !errors.Is(err, errNoFolder) {
		status = http.StatusBadRequest
		markFolder(w)
	}
	scanReply(w, status, err.Error(), "bad")
}

// pickPath resolves the folder a save or name request names: the configured
// default when raw is empty, a configured scan folder even when it lies
// outside the roots, or a folder inside a root. A folder inside a root is
// opened through the tree, so a link swapped after the check leads nowhere
// else.
func (d *desk) pickPath(raw string) (pickedFolder, error) {
	if raw == "" {
		if len(d.folders) == 0 {
			return pickedFolder{}, errNoFolder
		}
		return pickedFolder{path: filepath.Clean(d.folders[0].Path)}, nil
	}
	if raw != "~" && !strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "~/") {
		return pickedFolder{}, errors.New(pickFolderText)
	}
	abs := expandPath(raw)
	if abs == "" || !filepath.IsAbs(abs) {
		return pickedFolder{}, errors.New(pickFolderText)
	}
	abs = filepath.Clean(abs)
	for _, f := range d.folders {
		if f.Path != "" && filepath.Clean(f.Path) == abs {
			return pickedFolder{path: abs}, nil
		}
	}
	if len(d.roots) == 0 {
		return pickedFolder{}, errors.New(pickFolderText)
	}
	got, err := d.tree().Resolve(abs)
	if err != nil {
		return pickedFolder{}, folderError(err)
	}
	return pickedFolder{path: got, inRoot: true}, nil
}

// presetFolder checks a preset's folder, the name of a folder of the config or
// a path that starts with / or ~/ and may be saved to. It returns the path as
// the page names it.
func (d *desk) presetFolder(raw string) (string, error) {
	for _, f := range d.folders {
		if f.Name == raw {
			return folderParam(f.Path), nil
		}
	}
	if !strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "~/") {
		return "", errors.New("There is no such folder in skrá's config.")
	}
	p, err := d.pickPath(raw)
	if err != nil {
		return "", err
	}
	return folderParam(p.path), nil
}

// folderWord is how a preset keeps the folder the page names param: by its name
// when the config has it, so that the preset follows a folder that moves.
func (d *desk) folderWord(param string) string {
	for _, f := range d.folders {
		if folderParam(f.Path) == param {
			return f.Name
		}
	}
	return param
}

// openPickedFolder opens the folder a name preview or a save is about. A
// folder inside a root comes back as /proc/self/fd/<descriptor> of the open
// directory, which the caller closes when it is done. A configured folder
// keeps its path, as it may not be there yet; openSaveFolder opens it.
func (d *desk) openPickedFolder(p pickedFolder) (dir string, open *os.File, err error) {
	if !p.inRoot {
		return p.path, nil, nil
	}
	f, err := d.tree().Open(p.path)
	if err != nil {
		return "", nil, folderError(err)
	}
	return fmt.Sprintf("/proc/self/fd/%d", f.Fd()), f, nil
}

// oPath is Linux's O_PATH, which package syscall does not have. It opens a
// folder that may be written to but not read.
const oPath = 0x200000

// saveFolder is the open folder a save writes into, and the folders that were
// made for it, outermost first.
type saveFolder struct {
	f    *os.File
	made []string
}

// keep leaves the folders that were made, as a scan is in them now.
func (o *saveFolder) keep() { o.made = nil }

// Close closes the folder and removes the folders that were made for a save
// that failed. Rmdir takes only an empty folder, never a link or a file that
// is in its place by now.
func (o *saveFolder) Close() {
	_ = o.f.Close()
	for i := len(o.made) - 1; i >= 0; i-- {
		_ = syscall.Rmdir(o.made[i])
	}
}

// openSaveFolder opens the folder a save writes to, as openPickedFolder does,
// and a configured folder too, which it makes when it is missing. All files of
// the save so land in one folder, even when a link on the way to it is swapped
// meanwhile. The caller closes it, and calls keep when the scan is saved.
func (d *desk) openSaveFolder(p pickedFolder) (dir string, open *saveFolder, err error) {
	if p.inRoot {
		dir, f, err := d.openPickedFolder(p)
		return dir, &saveFolder{f: f}, err
	}
	made, err := scan.MakeFolder(p.path)
	open = &saveFolder{made: made}
	if err == nil {
		open.f, err = os.OpenFile(p.path, oPath|syscall.O_DIRECTORY, 0)
	}
	if err != nil {
		open.Close()
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d", open.f.Fd()), open, nil
}

// pickedError is err for the log of a save into folder, without the descriptor
// dir that the save wrote through.
func pickedError(err error, dir, folder string) error {
	if dir == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), dir, folder))
}

// pickedPaths names the files a save wrote by the folder the person picked,
// never by the descriptor they were reached through.
func pickedPaths(paths []string, folder string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Join(folder, filepath.Base(p))
	}
	return out
}

// folderStatus is the status and sentence for a folder that cannot be shown
// or taken.
func folderStatus(err error) (int, string) {
	user := folderError(err)
	switch {
	case errors.Is(err, folders.ErrOutside):
		return http.StatusBadRequest, user.Error()
	case errors.Is(err, fs.ErrNotExist):
		return http.StatusNotFound, user.Error()
	}
	return http.StatusBadRequest, user.Error()
}

// --- the folder picker's routes ---

func (s *Server) folderRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /folders", s.folderList)
	mux.HandleFunc("POST /folders/new", s.folderNew)
}

type folderCrumb struct{ Name, Path string }

type folderLink struct{ Name, Path string }

// folderListView is the picker's fragment: the way from a root as links, the
// folders in the current one, and when no path is given with several roots,
// the roots to start at.
type folderListView struct {
	Path   string
	Crumbs []folderCrumb
	Dirs   []folderLink
	Roots  []folderLink
	More   bool
}

// relUnder returns path relative to root when path is root or lies under it.
func relUnder(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// rootOf finds the root that holds the folder at clean, first by the path as
// written and then by the paths every link resolves to, so a root that is a
// link itself and a folder reached through it both match.
func rootOf(tree folders.Tree, clean string) (folders.Root, string, bool) {
	var best folders.Root
	bestRel, bestLen := "", -1
	for _, r := range tree.Roots {
		if r.Path == "" || !filepath.IsAbs(r.Path) {
			continue
		}
		rp := filepath.Clean(r.Path)
		if rel, ok := relUnder(rp, clean); ok && len(rp) > bestLen {
			best, bestRel, bestLen = r, rel, len(rp)
		}
	}
	if bestLen >= 0 {
		return best, bestRel, true
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return folders.Root{}, "", false
	}
	for _, r := range tree.Roots {
		if r.Path == "" || !filepath.IsAbs(r.Path) {
			continue
		}
		rr, err := filepath.EvalSymlinks(filepath.Clean(r.Path))
		if err != nil {
			continue
		}
		if rel, ok := relUnder(rr, real); ok && len(rr) > bestLen {
			best, bestRel, bestLen = r, rel, len(rr)
		}
	}
	if bestLen < 0 {
		return folders.Root{}, "", false
	}
	return best, bestRel, true
}

func (s *Server) folderList(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	tree := d.tree()
	if len(tree.Roots) == 0 {
		reply(w, http.StatusBadRequest, noRootsText)
		return
	}
	raw := r.URL.Query().Get("path")
	if raw == "" {
		if len(tree.Roots) == 1 {
			raw = tree.Roots[0].Path
		} else {
			v := folderListView{}
			for _, root := range tree.Roots {
				v.Roots = append(v.Roots, folderLink{Name: root.Name, Path: folderParam(root.Path)})
			}
			s.fragment(w, "folders", v, renderFailedText)
			return
		}
	}
	abs := expandPath(raw)
	if abs == "" || !filepath.IsAbs(abs) {
		markFolder(w)
		reply(w, http.StatusBadRequest, pickFolderText)
		return
	}
	clean, err := tree.Resolve(filepath.Clean(abs))
	if err != nil {
		status, text := folderStatus(err)
		markFolder(w)
		reply(w, status, text)
		return
	}
	root, rel, ok := rootOf(tree, clean)
	if !ok {
		markFolder(w)
		reply(w, http.StatusBadRequest, folders.ErrOutside.Error())
		return
	}
	current := filepath.Clean(root.Path)
	if rel != "." && rel != "" {
		current = filepath.Join(current, rel)
	}
	dirs, more, err := tree.List(current)
	if err != nil {
		status, text := folderStatus(err)
		markFolder(w)
		reply(w, status, text)
		return
	}
	v := folderListView{Path: folderParam(current), More: more}
	v.Crumbs = append(v.Crumbs, folderCrumb{Name: root.Name, Path: folderParam(root.Path)})
	at := filepath.Clean(root.Path)
	if rel != "." && rel != "" {
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			at = filepath.Join(at, part)
			v.Crumbs = append(v.Crumbs, folderCrumb{Name: part, Path: folderParam(at)})
		}
	}
	for _, name := range dirs {
		v.Dirs = append(v.Dirs, folderLink{Name: name, Path: folderParam(filepath.Join(current, name))})
	}
	s.fragment(w, "folders", v, renderFailedText)
}

// folderNew makes a folder below the one the panel shows. The new folder is
// named by the path the person sees, never by a descriptor.
func (s *Server) folderNew(w http.ResponseWriter, r *http.Request) {
	d := s.desk(r)
	tree := d.tree()
	if len(tree.Roots) == 0 {
		reply(w, http.StatusBadRequest, noRootsText)
		return
	}
	if err := r.ParseForm(); err != nil {
		reply(w, http.StatusBadRequest, "The form could not be read. Reload the page and try again.")
		return
	}
	raw, name := r.PostFormValue("path"), r.PostFormValue("name")
	abs := expandPath(raw)
	if raw == "" || abs == "" || !filepath.IsAbs(abs) {
		reply(w, http.StatusBadRequest, "Pick the folder the new one goes into.")
		return
	}
	abs = filepath.Clean(abs)
	parent, err := tree.Resolve(abs)
	if err != nil {
		status, text := folderStatus(err)
		s.record(r, "folder.new", folderParam(abs), name, err)
		reply(w, status, text)
		return
	}
	dir, err := tree.Make(parent, name)
	if err != nil {
		s.record(r, "folder.new", folderParam(parent), name, err)
		status, text := http.StatusBadRequest, folderBadText
		switch {
		case errors.Is(err, fs.ErrExist):
			status, text = http.StatusConflict, fmt.Sprintf("A folder named %q is already here.", name)
		case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EROFS):
			status, text = http.StatusInternalServerError, "skrá may not write in "+folderParam(parent)+"."
		case errors.Is(err, folders.ErrOutside), strings.HasPrefix(err.Error(), "The folder "):
			text = err.Error()
		}
		reply(w, status, text)
		return
	}
	s.record(r, "folder.new", folderParam(dir), "in "+folderParam(parent), nil)
	reply(w, http.StatusOK, fmt.Sprintf("Made the folder %q.", name))
}
