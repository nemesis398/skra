// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	cfg, err := Load("/nonexistent")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != "127.0.0.1:7631" {
		t.Errorf("Listen = %q", cfg.Listen)
	}
	if cfg.CUPSSocket != "/run/cups/cups.sock" {
		t.Errorf("CUPSSocket = %q", cfg.CUPSSocket)
	}
	if cfg.User != os.Getenv("USER") {
		t.Errorf("User = %q, want %q", cfg.User, os.Getenv("USER"))
	}
	wantState := filepath.Join(os.Getenv("HOME"), ".local/state/skra")
	if cfg.StateDir != wantState {
		t.Errorf("StateDir = %q, want %q", cfg.StateDir, wantState)
	}
	if cfg.IdleExit != "5m" {
		t.Errorf("IdleExit = %q", cfg.IdleExit)
	}
	if len(cfg.DeclaredQueues) != 0 || cfg.CupsdConfManaged {
		t.Errorf("declared queues or cupsd_conf_managed not empty by default: %+v", cfg)
	}
}

func TestLoadOverrides(t *testing.T) {
	path := writeConfig(t, `{"listen":"127.0.0.1:9999","declared_queues":["Brother-MFC-J6975DW"],"cupsd_conf_managed":true}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != "127.0.0.1:9999" {
		t.Errorf("Listen = %q", cfg.Listen)
	}
	if len(cfg.DeclaredQueues) != 1 || cfg.DeclaredQueues[0] != "Brother-MFC-J6975DW" {
		t.Errorf("DeclaredQueues = %v", cfg.DeclaredQueues)
	}
	if !cfg.CupsdConfManaged {
		t.Error("CupsdConfManaged = false")
	}
	if cfg.CUPSSocket != "/run/cups/cups.sock" || cfg.IdleExit != "5m" {
		t.Errorf("defaults lost: %+v", cfg)
	}
}

func TestLoadRejectsNonLoopback(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:7631", ":7631", "192.168.1.5:7631", "example.org:7631", "[::]:7631", "nonsense"} {
		path := writeConfig(t, `{"listen":"`+listen+`"}`)
		_, err := Load(path)
		if err == nil {
			t.Errorf("listen %q accepted", listen)
			continue
		}
		if !strings.Contains(err.Error(), "listen") {
			t.Errorf("listen %q: error %q does not name listen", listen, err)
		}
	}
}

// The request guard allows a Host of 127.0.0.1 or localhost only, so a
// listen address that a browser would reach under another name is refused.
func TestLoadRejectsLoopbackTheGuardRefuses(t *testing.T) {
	for _, listen := range []string{"[::1]:7631", "127.0.0.2:7631", "127.1:7631", "[::ffff:127.0.0.1]:7631", "LOCALHOST:7631"} {
		_, err := Load(writeConfig(t, `{"listen":"`+listen+`"}`))
		if err == nil || !strings.Contains(err.Error(), "listen") || !strings.Contains(err.Error(), "127.0.0.1 or localhost") {
			t.Errorf("listen %q: err = %v", listen, err)
		}
	}
}

// A listen address needs a port a browser can name in the Host header: an
// empty port or port 0 would have net.Listen pick one at random.
func TestLoadRejectsAPortTheGuardCannotName(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:", "localhost:", "127.0.0.1:0", "localhost:0", "127.0.0.1:00", "127.0.0.1:65536", "127.0.0.1:-1", "127.0.0.1:ipp"} {
		_, err := Load(writeConfig(t, `{"listen":"`+listen+`"}`))
		if err == nil || !strings.Contains(err.Error(), "listen") || !strings.Contains(err.Error(), "1 to 65535") {
			t.Errorf("listen %q: err = %v", listen, err)
		}
	}
}

func TestLoadAcceptsLoopbackForms(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:1", "127.0.0.1:7631", "127.0.0.1:65535", "localhost:7631"} {
		if _, err := Load(writeConfig(t, `{"listen":"`+listen+`"}`)); err != nil {
			t.Errorf("listen %q rejected: %v", listen, err)
		}
	}
}

func TestLoadRejectsBadJSON(t *testing.T) {
	if _, err := Load(writeConfig(t, `{"listen":`)); err == nil {
		t.Error("broken JSON accepted")
	}
	if _, err := Load(writeConfig(t, `{"listn":"127.0.0.1:1"}`)); err == nil {
		t.Error("unknown key accepted")
	}
}

// Load parses idle_exit once; IdleDuration hands out what it parsed.
func TestIdleDuration(t *testing.T) {
	cfg, err := Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.IdleDuration(); got != 5*time.Minute {
		t.Errorf("default IdleDuration = %v, want 5m", got)
	}
	for in, want := range map[string]time.Duration{"90s": 90 * time.Second, "1h": time.Hour, "0s": 0} {
		cfg, err := Load(writeConfig(t, `{"idle_exit":"`+in+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.IdleDuration(); got != want {
			t.Errorf("idle_exit %q: IdleDuration = %v, want %v", in, got, want)
		}
	}
	cfg, err = Load(writeConfig(t, `{"listen":"127.0.0.1:9999"}`))
	if err != nil || cfg.IdleDuration() != 5*time.Minute {
		t.Errorf("a file without idle_exit: IdleDuration = %v, %v; want 5m", cfg.IdleDuration(), err)
	}
}

func TestLoadRejectsBadIdleExit(t *testing.T) {
	_, err := Load(writeConfig(t, `{"idle_exit":"soon"}`))
	if err == nil || !strings.Contains(err.Error(), "idle_exit") {
		t.Errorf("err = %v", err)
	}
}

func TestDefaultPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/home/x")
	if got := DefaultPath(); got != "/home/x/.config/skra/config.json" {
		t.Errorf("DefaultPath = %q", got)
	}
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if got := DefaultPath(); got != "/xdg/skra/config.json" {
		t.Errorf("DefaultPath = %q", got)
	}
}

func TestConfigScanners(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"scanners":[{"name":"skrá fake scanner","url":"http://127.0.0.1:8632/eSCL"}]}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Scanners) != 1 || cfg.Scanners[0] != (Scanner{Name: "skrá fake scanner", URL: "http://127.0.0.1:8632/eSCL"}) {
		t.Errorf("Scanners = %+v", cfg.Scanners)
	}
	for _, sc := range []string{
		`{"name":"x","url":"http://mika:secret@192.0.2.7/eSCL"}`,
		`{"name":"x","url":"http://mika@192.0.2.7/eSCL"}`,
		`{"name":"x","url":"ftp://192.0.2.7/eSCL"}`,
		`{"name":"x","url":"ipp://192.0.2.7/eSCL"}`,
		`{"name":"x","url":"192.0.2.7/eSCL"}`,
		`{"name":"x","url":"http:///eSCL"}`,
		`{"name":"x","url":"http://%zz/eSCL"}`,
		`{"name":"x","url":""}`,
		`{"name":"","url":"http://192.0.2.7/eSCL"}`,
		`{"name":"  ","url":"http://192.0.2.7/eSCL"}`,
		`{"url":"http://192.0.2.7/eSCL"}`,
	} {
		_, err := Load(writeConfig(t, `{"scanners":[`+sc+`]}`))
		if err == nil || !strings.Contains(err.Error(), "scanners") {
			t.Errorf("scanner %s: err = %v", sc, err)
		}
	}
	if _, err := Load(writeConfig(t, `{"scanners":[{"name":"Brother","url":"https://192.0.2.7:443/eSCL"}]}`)); err != nil {
		t.Errorf("https scanner refused: %v", err)
	}
}

func TestScanFolder(t *testing.T) {
	t.Setenv("HOME", "/home/x")
	cfg, err := Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ScanFolder != "/home/x/Nextcloud/Documents/Scans" {
		t.Errorf("ScanFolder = %q", cfg.ScanFolder)
	}
	if len(cfg.Scanners) != 0 {
		t.Errorf("Scanners = %v, want none by default", cfg.Scanners)
	}
	cfg, err = Load(writeConfig(t, `{"scan_folder":"/srv/scans"}`))
	if err != nil || cfg.ScanFolder != "/srv/scans" {
		t.Errorf("ScanFolder = %q, %v", cfg.ScanFolder, err)
	}
}

// A scan folder may start with ~/ for the home directory. Anything else must
// be an absolute path, so a save never lands relative to wherever skra was
// started, and an empty one is refused.
func TestScanFolderPath(t *testing.T) {
	t.Setenv("HOME", "/home/x")
	for in, want := range map[string]string{
		`~/Nextcloud/Documents/Scans`: "/home/x/Nextcloud/Documents/Scans",
		`~/Scans/`:                    "/home/x/Scans",
		`/srv//scans/`:                "/srv/scans",
	} {
		cfg, err := Load(writeConfig(t, `{"scan_folder":"`+in+`"}`))
		if err != nil || cfg.ScanFolder != want {
			t.Errorf("scan_folder %q: got %q, %v; want %q", in, cfg.ScanFolder, err, want)
		}
	}
	for _, in := range []string{``, `  `, `Scans`, `./Scans`, `~Scans`, `~`, `~mika/Scans`} {
		_, err := Load(writeConfig(t, `{"scan_folder":"`+in+`"}`))
		if err == nil || !strings.Contains(err.Error(), "scan_folder") {
			t.Errorf("scan_folder %q: err = %v", in, err)
		}
	}
}

func TestPaperlessIsOptional(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Paperless != nil {
		t.Errorf("Paperless = %+v, want nil", cfg.Paperless)
	}
}

func TestPaperlessURLMustBeHTTPS(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"http", "http://h", true},
		{"path", "https://h/x", true},
		{"user info", "https://u:p@h", true},
		{"no host", "https://", true},
		{"query", "https://h?x=1", true},
		{"fragment", "https://h#f", true},
		{"bare host", "https://h", false},
		{"root path", "https://h/", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, `{"paperless": {"url": "`+tc.url+`", "token_file": "/t"}}`))
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if cfg.Paperless == nil || cfg.Paperless.URL != tc.url {
					t.Errorf("Paperless = %+v", cfg.Paperless)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load(%q) = nil error", tc.url)
			}
			if !strings.Contains(err.Error(), "paperless.url") {
				t.Errorf("error %q does not name paperless.url", err)
			}
		})
	}
}

func TestPaperlessTokenFile(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		want    string
		wantErr bool
	}{
		{"home", "~/t", filepath.Join(os.Getenv("HOME"), "t"), false},
		{"absolute", "/a/../t", "/t", false},
		{"relative", "t", "", true},
		{"empty", "", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, `{"paperless": {"url": "https://h", "token_file": "`+tc.file+`"}}`))
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "paperless.token_file") {
					t.Fatalf("err = %v, want one naming paperless.token_file", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Paperless.TokenFile != tc.want {
				t.Errorf("TokenFile = %q, want %q", cfg.Paperless.TokenFile, tc.want)
			}
		})
	}
}

func TestPaperlessTokenFileExpandsHome(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"paperless": {"url": "https://h", "token_file": "~/t"}}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := filepath.Join(os.Getenv("HOME"), "t"); cfg.Paperless.TokenFile != want {
		t.Errorf("TokenFile = %q, want %q", cfg.Paperless.TokenFile, want)
	}
}

func TestPaperlessUnknownKeyIsAnError(t *testing.T) {
	_, err := Load(writeConfig(t, `{"paperless": {"url": "https://h", "token_file": "/t", "x": 1}}`))
	if err == nil {
		t.Fatal("Load accepted an unknown key inside paperless")
	}
}

func TestScanFoldersDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(writeConfig(t, `{}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Folder{Name: "Scans", Path: filepath.Join(home, "Nextcloud", "Documents", "Scans")}
	if len(cfg.ScanFolders) != 1 || cfg.ScanFolders[0] != want {
		t.Errorf("no key: ScanFolders = %+v, want [%+v]", cfg.ScanFolders, want)
	}
	cfg, err = Load(writeConfig(t, `{"scan_folder":"/x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ScanFolders) != 1 || cfg.ScanFolders[0] != (Folder{Name: "Scans", Path: "/x"}) {
		t.Errorf("scan_folder alone: ScanFolders = %+v, want [{Scans /x}]", cfg.ScanFolders)
	}
	cfg, err = Load("/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ScanFolders) != 1 || cfg.ScanFolders[0] != want {
		t.Errorf("no file: ScanFolders = %+v, want [%+v]", cfg.ScanFolders, want)
	}
}

func TestScanFoldersList(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(writeConfig(t, `{"scan_folders":[{"name":"A","path":"~/a"},{"name":"B","path":"/b"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Folder{{Name: "A", Path: filepath.Join(home, "a")}, {Name: "B", Path: "/b"}}
	if len(cfg.ScanFolders) != 2 || cfg.ScanFolders[0] != want[0] || cfg.ScanFolders[1] != want[1] {
		t.Errorf("ScanFolders = %+v, want %+v", cfg.ScanFolders, want)
	}
	if cfg.ScanFolder != want[0].Path {
		t.Errorf("ScanFolder = %q, want the first folder %q", cfg.ScanFolder, want[0].Path)
	}
}

// encoding/json matches a key ignoring case, so the check of which key the
// file names does too.
func TestScanFoldersKeyIgnoresCase(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{name: "Scan_Folders", body: `{"Scan_Folders":[{"name":"A","path":"/a"},{"name":"B","path":"/b"}]}`},
		{name: "SCAN_FOLDERS", body: `{"SCAN_FOLDERS":[{"name":"A","path":"/a"},{"name":"B","path":"/b"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, tc.body))
			if err != nil {
				t.Fatal(err)
			}
			want := []Folder{{Name: "A", Path: "/a"}, {Name: "B", Path: "/b"}}
			if len(cfg.ScanFolders) != 2 || cfg.ScanFolders[0] != want[0] || cfg.ScanFolders[1] != want[1] || cfg.ScanFolder != "/a" {
				t.Errorf("ScanFolders = %+v, ScanFolder = %q; want %+v", cfg.ScanFolders, cfg.ScanFolder, want)
			}
		})
	}
}

func TestScanFoldersRefused(t *testing.T) {
	for _, c := range []struct{ name, body string }{
		{"both keys", `{"scan_folder":"/x","scan_folders":[{"name":"A","path":"/a"}]}`},
		{"both keys in another case", `{"SCAN_FOLDER":"/x","Scan_Folders":[{"name":"A","path":"/a"}]}`},
		{"the list in another case", `{"scan_folder":"/x","Scan_Folders":[{"name":"A","path":"/a"}]}`},
		{"the folder in another case", `{"SCAN_FOLDER":"/x","scan_folders":[{"name":"A","path":"/a"}]}`},
		{"empty list in another case", `{"Scan_Folders":[]}`},
		{"empty list", `{"scan_folders":[]}`},
		{"null", `{"scan_folders":null}`},
		{"empty name", `{"scan_folders":[{"name":"","path":"/a"}]}`},
		{"blank name", `{"scan_folders":[{"name":"  ","path":"/a"}]}`},
		{"same name twice", `{"scan_folders":[{"name":"A","path":"/a"},{"name":"A","path":"/b"}]}`},
		{"relative path", `{"scan_folders":[{"name":"A","path":"a"}]}`},
		{"empty path", `{"scan_folders":[{"name":"A","path":""}]}`},
	} {
		_, err := Load(writeConfig(t, c.body))
		if err == nil || !strings.Contains(err.Error(), "scan_folders") {
			t.Errorf("%s: error %v, want one that names scan_folders", c.name, err)
		}
	}
}

func TestFolderByName(t *testing.T) {
	cfg := Config{ScanFolders: []Folder{{Name: "A", Path: "/a"}, {Name: "B", Path: "/b"}}}
	if f, ok := cfg.Folder(""); !ok || f.Name != "A" {
		t.Errorf(`Folder("") = %+v, %v; want A`, f, ok)
	}
	if f, ok := cfg.Folder("B"); !ok || f.Path != "/b" {
		t.Errorf(`Folder("B") = %+v, %v; want B`, f, ok)
	}
	if _, ok := cfg.Folder("C"); ok {
		t.Error(`Folder("C") found a folder`)
	}
	old := Config{ScanFolder: "/old"}
	if f, ok := old.Folder(""); !ok || f != (Folder{Name: "Scans", Path: "/old"}) {
		t.Errorf(`a Config with only ScanFolder: Folder("") = %+v, %v; want {Scans /old}`, f, ok)
	}
	if _, ok := (Config{}).Folder(""); ok {
		t.Error("a Config without folders found one")
	}
}

func TestASNRangeConfig(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"asn_range":{"from":1,"to":9999,"printed":189}}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ASNRange == nil || *cfg.ASNRange != (ASNRange{From: 1, To: 9999, Printed: 189}) {
		t.Errorf("ASNRange = %+v", cfg.ASNRange)
	}
	if cfg.ASNElsewhere {
		t.Error("ASNElsewhere = true without the key")
	}
	for _, body := range []string{
		`{"asn_range":{"from":1,"to":189,"printed":0}}`,
		`{"asn_range":{"from":1,"to":189,"printed":189}}`,
		`{"asn_range":{"from":500,"to":688}}`,
		`{"asn_range":{"from":5000,"to":9999}}`,
		`{"asn_range":{"from":1,"to":99999,"printed":99999}}`,
	} {
		if _, err := Load(writeConfig(t, body)); err != nil {
			t.Errorf("valid %s: %v", body, err)
		}
	}
	for _, body := range []string{
		`{"asn_range":{"from":0,"to":9999,"printed":0}}`,
		`{"asn_range":{"from":1,"to":100000,"printed":0}}`,
		`{"asn_range":{"from":10,"to":10,"printed":9}}`,
		`{"asn_range":{"from":10,"to":5,"printed":9}}`,
		`{"asn_range":{"from":10,"to":999,"printed":8}}`,
		`{"asn_range":{"from":10,"to":999,"printed":1000}}`,
		// A range shorter than one sheet could never give one.
		`{"asn_range":{"from":1,"to":188}}`,
		`{"asn_range":{"from":500,"to":687}}`,
	} {
		_, err := Load(writeConfig(t, body))
		if err == nil || !strings.Contains(err.Error(), "asn_range") {
			t.Errorf("%s: err = %v, want one naming asn_range", body, err)
		}
	}
	cfg, err = Load(writeConfig(t, `{"asn_elsewhere":true}`))
	if err != nil {
		t.Fatalf("Load asn_elsewhere: %v", err)
	}
	if cfg.ASNRange != nil || !cfg.ASNElsewhere {
		t.Errorf("ASNRange = %+v, ASNElsewhere = %v", cfg.ASNRange, cfg.ASNElsewhere)
	}
}

func TestFolderRootsDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, path := range []string{writeConfig(t, `{}`), "/nonexistent"} {
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load(%s): %v", path, err)
		}
		want := []Folder{{Name: "Home", Path: home}}
		if len(cfg.FolderRoots) != 1 || cfg.FolderRoots[0] != want[0] {
			t.Errorf("Load(%s): FolderRoots = %+v, want %+v", path, cfg.FolderRoots, want)
		}
	}
}

// Without a home folder of its own, as in a service, there is no default root:
// it would be the whole disk, or wherever skrá was started.
func TestFolderRootsNeedAHome(t *testing.T) {
	path := writeConfig(t, `{"scan_folder":"/srv/scans"}`)
	for _, home := range []string{"", "home/x", ".", "/", "//"} {
		t.Setenv("HOME", home)
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("HOME=%q: %v", home, err)
		}
		if len(cfg.FolderRoots) != 0 {
			t.Errorf("HOME=%q: FolderRoots = %+v, want none", home, cfg.FolderRoots)
		}
	}
}

func TestFolderRootsList(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := Load(writeConfig(t, `{"folder_roots":[{"name":"Home","path":"~/Papers"},{"name":"Share","path":"/srv/share/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Folder{{Name: "Home", Path: filepath.Join(home, "Papers")}, {Name: "Share", Path: "/srv/share"}}
	if len(cfg.FolderRoots) != 2 || cfg.FolderRoots[0] != want[0] || cfg.FolderRoots[1] != want[1] {
		t.Errorf("FolderRoots = %+v, want %+v", cfg.FolderRoots, want)
	}
	cfg, err = Load(writeConfig(t, `{"Folder_Roots":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.FolderRoots) != 0 {
		t.Errorf("an empty folder_roots list gave %+v, want none", cfg.FolderRoots)
	}
}

func TestFolderRootsRefused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, c := range []struct{ name, body string }{
		{"null", `{"folder_roots":null}`},
		{"empty name", `{"folder_roots":[{"name":"","path":"/a"}]}`},
		{"blank name", `{"folder_roots":[{"name":"  ","path":"/a"}]}`},
		{"same name twice", `{"folder_roots":[{"name":"A","path":"/a"},{"name":"A","path":"/b"}]}`},
		{"relative path", `{"folder_roots":[{"name":"A","path":"a"}]}`},
		{"empty path", `{"folder_roots":[{"name":"A","path":""}]}`},
	} {
		_, err := Load(writeConfig(t, c.body))
		if err == nil || !strings.Contains(err.Error(), "folder_roots") {
			t.Errorf("%s: error %v, want one that names folder_roots", c.name, err)
		}
	}
}

// The title model may be reached over https, or over plain http only on this
// machine. It never carries a user name or password in its address, and needs
// a model and an address. The token file is optional and expands ~/.
func TestAIRefusesPlainHTTP(t *testing.T) {
	for _, raw := range []string{
		"http://example.com/v1",
		"http://192.0.2.1/v1",
		"http://10.0.0.1:11434/v1",
		"ftp://example.com/v1",
		"https://",
		"https://user:pass@example.com/v1",
		"https://user@example.com/v1",
	} {
		cfg, err := Load(writeConfig(t, `{"title_ai": {"url": "`+raw+`", "model": "m"}}`))
		if err == nil {
			t.Errorf("title_ai.url %q accepted: %+v", raw, cfg.TitleAI)
			continue
		}
		if !strings.Contains(err.Error(), "title_ai.url") {
			t.Errorf("title_ai.url %q: error %q does not name title_ai.url", raw, err)
		}
	}
	for _, raw := range []string{
		"https://api.example.com/v1",
		"http://localhost:11434/v1",
		"http://127.0.0.1:11434/v1",
		"http://127.0.0.2:11434/v1",
		"http://[::1]:11434/v1",
	} {
		cfg, err := Load(writeConfig(t, `{"title_ai": {"url": "`+raw+`", "model": "m"}}`))
		if err != nil {
			t.Errorf("title_ai.url %q rejected: %v", raw, err)
			continue
		}
		if cfg.TitleAI == nil || cfg.TitleAI.URL != raw || cfg.TitleAI.Model != "m" {
			t.Errorf("title_ai.url %q: TitleAI = %+v", raw, cfg.TitleAI)
		}
	}
}

func TestTitleAIChecks(t *testing.T) {
	for _, tc := range []struct {
		name, body, param string
	}{
		{"no url", `{"title_ai": {"model": "m"}}`, "title_ai.url"},
		{"no model", `{"title_ai": {"url": "https://h/v1"}}`, "title_ai.model"},
		{"relative token file", `{"title_ai": {"url": "https://h/v1", "model": "m", "token_file": "t"}}`, "title_ai.token_file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.param) {
				t.Errorf("err = %v, want one naming %s", err, tc.param)
			}
		})
	}
	// Without token_file the key stays absent and nothing is needed.
	cfg, err := Load(writeConfig(t, `{"title_ai": {"url": "https://h/v1", "model": "m"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TitleAI == nil || cfg.TitleAI.TokenFile != "" {
		t.Errorf("TitleAI = %+v, want no token file", cfg.TitleAI)
	}
	// A token file expands ~/ like the Paperless one.
	cfg, err = Load(writeConfig(t, `{"title_ai": {"url": "https://h/v1", "model": "m", "token_file": "~/t"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(os.Getenv("HOME"), "t"); cfg.TitleAI.TokenFile != want {
		t.Errorf("TokenFile = %q, want %q", cfg.TitleAI.TokenFile, want)
	}
	if _, err := Load(writeConfig(t, `{"title_ai": {"url": "https://h/v1", "model": "m", "x": 1}}`)); err == nil {
		t.Error("Load accepted an unknown key inside title_ai")
	}
}
