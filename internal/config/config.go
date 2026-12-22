// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads skra's JSON configuration. A missing file is not an
// error: every key has a default, so the service runs without any config.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the content of ~/.config/skra/config.json.
type Config struct {
	Listen           string   `json:"listen"`
	CUPSSocket       string   `json:"cups_socket"`
	User             string   `json:"user"`
	StateDir         string   `json:"state_dir"`
	DeclaredQueues   []string `json:"declared_queues"`
	CupsdConfManaged bool     `json:"cupsd_conf_managed"`
	IdleExit         string   `json:"idle_exit"`
	// Scanners are scanners Mika names by hand, listed before the ones the
	// network announces.
	Scanners []Scanner `json:"scanners"`
	// ScanFolder is the folder scans are saved to unless Mika picks another:
	// the old single-folder key. After Load it holds the first folder of
	// ScanFolders.
	ScanFolder string `json:"scan_folder"`
	// ScanFolders are the folders a scan can be saved to, picked by name; the
	// first is the default. Load never leaves it empty: without the key it is
	// one folder "Scans" at ScanFolder.
	ScanFolders []Folder `json:"scan_folders"`
	// FolderRoots are the folders a scan may be saved anywhere under, each a
	// name and a path. The picker lists the folders below them. Without the
	// key it is one root "Home" at the home folder; an empty list turns the
	// picker off.
	FolderRoots []Folder `json:"folder_roots"`
	// Paperless is the Paperless-ngx scans are sent to. Nil when the key is
	// absent.
	Paperless *Paperless `json:"paperless"`
	// TitleAI is the language model that suggests a title from a page's text.
	// Nil when the key is absent, which is off.
	TitleAI *TitleAI `json:"title_ai"`
	// ASNRange is the range of archive serial numbers this skrá prints on
	// labels. Nil when the key is absent, and then the Settings tab has no
	// label section.
	ASNRange *ASNRange `json:"asn_range"`
	// ASNElsewhere says another skrá prints this Paperless's labels, so the
	// Settings tab says where they are made when Paperless is set up too.
	ASNElsewhere bool `json:"asn_elsewhere"`

	// idle is IdleExit as Load parsed it.
	idle time.Duration
}

// IdleDuration returns idle_exit as a duration, parsed once by Load. A
// Config that did not come from Load gives 0.
func (c Config) IdleDuration() time.Duration { return c.idle }

// Scanner is a scanner in the config: a name to show and the URL of its eSCL
// root, such as http://192.0.2.7:80/eSCL.
type Scanner struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Folder is a folder scans can be saved to: the name the page shows and its
// absolute path.
type Folder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// defaultFolderName names the one folder of a config without scan_folders.
const defaultFolderName = "Scans"

// Folder returns the scan folder with that name, or the first one for an
// empty name. A Config that did not come from Load and has only ScanFolder
// has that one folder, named Scans.
func (c Config) Folder(name string) (Folder, bool) {
	folders := c.ScanFolders
	if len(folders) == 0 && c.ScanFolder != "" {
		folders = []Folder{{Name: defaultFolderName, Path: c.ScanFolder}}
	}
	if len(folders) == 0 {
		return Folder{}, false
	}
	if name == "" {
		return folders[0], true
	}
	for _, f := range folders {
		if f.Name == name {
			return f, true
		}
	}
	return Folder{}, false
}

// Paperless is where scans are sent: the https address of a Paperless-ngx and
// the file that holds its API token.
type Paperless struct {
	URL       string `json:"url"`
	TokenFile string `json:"token_file"`
}

// TitleAI is the OpenAI-compatible chat/completions address of a model that
// suggests a title from a page's text, its model name and the optional file
// that holds its API token.
type TitleAI struct {
	URL       string `json:"url"`
	Model     string `json:"model"`
	TokenFile string `json:"token_file"`
}

// ASNRange is the archive serial numbers skrá hands out for labels: from and
// to are the ends of the range, and printed is the last number printed before
// skrá kept the record in its store, 0 when there was none.
type ASNRange struct {
	From    int `json:"from"`
	To      int `json:"to"`
	Printed int `json:"printed"`
}

func defaults() Config {
	home := os.Getenv("HOME")
	scans := filepath.Join(home, "Nextcloud", "Documents", "Scans")
	// Without a home folder of its own, as in a service, there is no default
	// root: it would be the whole disk or wherever skra was started.
	var roots []Folder
	if root := filepath.Clean(home); filepath.IsAbs(root) && root != "/" {
		roots = []Folder{{Name: "Home", Path: root}}
	}
	return Config{
		Listen:      "127.0.0.1:7631",
		CUPSSocket:  "/run/cups/cups.sock",
		User:        os.Getenv("USER"),
		StateDir:    filepath.Join(home, ".local", "state", "skra"),
		IdleExit:    "5m",
		idle:        5 * time.Minute,
		ScanFolder:  scans,
		ScanFolders: []Folder{{Name: defaultFolderName, Path: scans}},
		FolderRoots: roots,
	}
}

// DefaultPath returns $XDG_CONFIG_HOME/skra/config.json, or
// ~/.config/skra/config.json when XDG_CONFIG_HOME is unset.
func DefaultPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(base, "skra", "config.json")
}

// Load reads path over the defaults. A missing file gives the defaults. An
// unknown key, a listen address on another host than 127.0.0.1 or localhost
// or without a port from 1 to 65535, an idle_exit that is not a duration, a
// scanner without a name or without a plain http or https URL, a scan_folder
// that is empty or neither absolute nor under ~/, or a scan_folders list that
// is empty, holds such a path, a folder without a name or one name twice, or
// comes with scan_folder, is an error. folder_roots follows scan_folders'
// rules, except that an empty list is allowed and turns the picker off, and
// null is refused.
func Load(path string) (Config, error) {
	cfg := defaults()
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return cfg, nil
	case err != nil:
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := scanFolders(&cfg, data); err != nil {
		return Config{}, err
	}
	if err := folderRoots(&cfg, data); err != nil {
		return Config{}, err
	}
	if cfg.Paperless != nil {
		if cfg.Paperless.TokenFile, err = tokenFile(cfg.Paperless.TokenFile); err != nil {
			return Config{}, fmt.Errorf("paperless.token_file: %w", err)
		}
	}
	if cfg.TitleAI != nil && cfg.TitleAI.TokenFile != "" {
		if cfg.TitleAI.TokenFile, err = titleTokenFile(cfg.TitleAI.TokenFile); err != nil {
			return Config{}, fmt.Errorf("title_ai.token_file: %w", err)
		}
	}
	if err := validate(cfg); err != nil {
		return Config{}, err
	}
	if cfg.idle, err = time.ParseDuration(cfg.IdleExit); err != nil {
		return Config{}, fmt.Errorf("idle_exit: %w", err)
	}
	return cfg, nil
}

// scanFolders checks and expands scan_folder or scan_folders, which a file
// may not both hold, and leaves cfg.ScanFolders with at least one folder and
// cfg.ScanFolder at the first. data is the file, read again only to see
// which of the two keys it names: the default scan_folder is no key. The
// keys are matched ignoring case, as encoding/json matches them.
func scanFolders(cfg *Config, data []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	hasOne, hasList := false, false
	for k := range keys {
		hasOne = hasOne || strings.EqualFold(k, "scan_folder")
		hasList = hasList || strings.EqualFold(k, "scan_folders")
	}
	if !hasList {
		dir, err := scanFolder(cfg.ScanFolder)
		if err != nil {
			return fmt.Errorf("scan_folder: %w", err)
		}
		cfg.ScanFolder = dir
		cfg.ScanFolders = []Folder{{Name: defaultFolderName, Path: dir}}
		return nil
	}
	if hasOne {
		return errors.New("scan_folders: the config holds scan_folder as well; list that folder in scan_folders and drop scan_folder")
	}
	if len(cfg.ScanFolders) == 0 {
		return errors.New("scan_folders: empty; list at least one folder, such as {\"name\":\"Scans\",\"path\":\"~/Nextcloud/Documents/Scans\"}")
	}
	seen := make(map[string]bool, len(cfg.ScanFolders))
	for i, f := range cfg.ScanFolders {
		if strings.TrimSpace(f.Name) == "" {
			return fmt.Errorf("scan_folders[%d]: no name", i)
		}
		if seen[f.Name] {
			return fmt.Errorf("scan_folders[%d]: the name %q comes twice", i, f.Name)
		}
		seen[f.Name] = true
		dir, err := scanFolder(f.Path)
		if err != nil {
			return fmt.Errorf("scan_folders[%d] (%s): %w", i, f.Name, err)
		}
		cfg.ScanFolders[i].Path = dir
	}
	cfg.ScanFolder = cfg.ScanFolders[0].Path
	return nil
}

// folderRoots checks folder_roots, whose paths follow scan_folders' rules and
// whose names are unique and not empty. A list may be empty, which turns the
// picker off; null is refused. The keys are matched ignoring case, as
// encoding/json matches them.
func folderRoots(cfg *Config, data []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	has := false
	for k := range keys {
		has = has || strings.EqualFold(k, "folder_roots")
	}
	if !has {
		return nil // the default root stands
	}
	if cfg.FolderRoots == nil {
		return errors.New(`folder_roots: null; list folders as {"name":"Home","path":"~/"} or [] to turn the picker off`)
	}
	seen := make(map[string]bool, len(cfg.FolderRoots))
	for i, f := range cfg.FolderRoots {
		if strings.TrimSpace(f.Name) == "" {
			return fmt.Errorf("folder_roots[%d]: no name", i)
		}
		if seen[f.Name] {
			return fmt.Errorf("folder_roots[%d]: the name %q comes twice", i, f.Name)
		}
		seen[f.Name] = true
		dir, err := scanFolder(f.Path)
		if err != nil {
			return fmt.Errorf("folder_roots[%d] (%s): %w", i, f.Name, err)
		}
		cfg.FolderRoots[i].Path = dir
	}
	return nil
}

// scanFolder turns a leading ~/ into the home directory and requires an
// absolute path after that, so a scan is never saved relative to wherever
// skra was started. The path comes back cleaned.
func scanFolder(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("empty; name the folder scans are saved to")
	}
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(os.Getenv("HOME"), rest)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%q is not an absolute path; write it as /… or ~/…", dir)
	}
	return filepath.Clean(dir), nil
}

// tokenFile expands a leading ~/ and requires an absolute path, the way
// scanFolder does. The path comes back cleaned.
func tokenFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty; name the file that holds the Paperless API token")
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(os.Getenv("HOME"), rest)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path; write it as /… or ~/…", path)
	}
	return filepath.Clean(path), nil
}

// titleTokenFile expands a leading ~/ and requires an absolute path for the
// title model's token file, as tokenFile does for Paperless.
func titleTokenFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty; name the file that holds the title model's API token")
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(os.Getenv("HOME"), rest)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path; write it as /… or ~/…", path)
	}
	return filepath.Clean(path), nil
}

func validate(cfg Config) error {
	if err := requireLoopback(cfg.Listen); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	for i, sc := range cfg.Scanners {
		if err := checkScanner(sc); err != nil {
			return fmt.Errorf("scanners[%d]: %w", i, err)
		}
	}
	if cfg.Paperless != nil {
		if err := checkPaperlessURL(cfg.Paperless.URL); err != nil {
			return fmt.Errorf("paperless.url: %w", err)
		}
	}
	if cfg.TitleAI != nil {
		if err := checkTitleAI(*cfg.TitleAI); err != nil {
			return err
		}
	}
	if cfg.ASNRange != nil {
		if err := checkASNRange(*cfg.ASNRange); err != nil {
			return err
		}
	}
	return nil
}

// checkASNRange requires the label range to hold five digit numbers and the
// last printed number to be 0 or between one before the start and the end.
func checkASNRange(r ASNRange) error {
	switch {
	case r.From < 1:
		return fmt.Errorf("asn_range.from: %d is below 1", r.From)
	case r.To > 99999:
		return fmt.Errorf("asn_range.to: %d is above 99999", r.To)
	case r.From >= r.To:
		return fmt.Errorf("asn_range: from %d must be below to %d", r.From, r.To)
	case r.Printed != 0 && r.Printed < r.From-1 || r.Printed > r.To:
		return fmt.Errorf("asn_range.printed: %d is not between %d and %d", r.Printed, r.From-1, r.To)
	}
	return nil
}

// checkPaperlessURL accepts an https address with a host and nothing else:
// no user name or password, no path beyond /, no query and no fragment. The
// API token goes to this address, so it never travels over plain http.
func checkPaperlessURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "https" {
		return fmt.Errorf("%q is not an https address", raw)
	}
	if u.User != nil {
		return fmt.Errorf("%q carries a user name", raw)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("no host in %q", raw)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("%q has a path; give only the host, such as https://paperless.example", raw)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("%q has a query or fragment; give only the host, such as https://paperless.example", raw)
	}
	return nil
}

// checkTitleAI checks the title model's address, model and optional token
// file. The address is https, or plain http only to this machine, never
// carries a user name or password, and the page text would be sent there, so
// a redirect is refused by the client as well.
func checkTitleAI(t TitleAI) error {
	if strings.TrimSpace(t.URL) == "" {
		return errors.New("title_ai.url: empty; name the model's address, such as https://api.example/v1")
	}
	if strings.TrimSpace(t.Model) == "" {
		return errors.New("title_ai.model: empty; name the model to ask")
	}
	u, err := url.Parse(t.URL)
	if err != nil {
		return fmt.Errorf("title_ai.url: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("title_ai.url: %q is not an https address", t.URL)
	}
	if u.User != nil {
		return fmt.Errorf("title_ai.url: %q carries a user name or password", t.URL)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("title_ai.url: no host in %q", t.URL)
	}
	if u.Scheme == "http" && !isLoopbackHost(host) {
		return fmt.Errorf("title_ai.url: %q is plain http to %s, which is not this machine; use https or a loopback address", t.URL, host)
	}
	return nil
}

// isLoopbackHost reports whether host is localhost or a loopback address.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkScanner accepts a scanner with a name and an http or https URL that
// has a host and no user name or password. The scanner client refuses the
// same URLs; the check here only reports them when skra starts.
func checkScanner(sc Scanner) error {
	if strings.TrimSpace(sc.Name) == "" {
		return errors.New("no name")
	}
	u, err := url.Parse(sc.URL)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q is not an http or https address", sc.URL)
	}
	if u.User != nil {
		return fmt.Errorf("%q carries a user name", sc.URL)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("no host in %q", sc.URL)
	}
	return nil
}

// requireLoopback accepts host:port where host is 127.0.0.1 or localhost,
// the two names the request guard allows in the Host header, and port is a
// number from 1 to 65535. An empty host, 0.0.0.0 and [::] would listen on
// every interface; another loopback address such as [::1] would be reached
// under a name the guard refuses. An empty port or port 0 would have the
// system pick a port at random, which no Host header names in advance.
func requireLoopback(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not host:port: %w", addr, err)
	}
	if host != "127.0.0.1" && host != "localhost" {
		return fmt.Errorf("%q is not allowed; skra only listens on 127.0.0.1 or localhost", addr)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("%q has no port skra can listen on; give one from 1 to 65535, such as 127.0.0.1:7631", addr)
	}
	return nil
}
