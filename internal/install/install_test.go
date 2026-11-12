package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

type rig struct {
	home  string
	out   bytes.Buffer
	calls []string
	host  Host
}

// newRig points HOME at a temporary directory and describes a host whose
// service-manager calls are only recorded.
func newRig(t *testing.T, goos string) *rig {
	t.Helper()
	r := &rig{home: t.TempDir()}
	t.Setenv("HOME", r.home)
	exe := filepath.Join(r.home, "build", "chatops-bot")
	writeFile(t, exe, "new binary", 0o755)
	r.host = Host{GOOS: goos, UID: 501, PATH: "/usr/bin:/bin", Exe: exe, Out: &r.out, Example: []byte(`{"chats": []}`),
		Run: func(name string, args ...string) error {
			r.calls = append(r.calls, name+" "+strings.Join(args, " "))
			if name == "fail" {
				return errors.New("failed")
			}
			return nil
		}}
	return r
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	tu.Must(t, os.MkdirAll(filepath.Dir(path), 0o755) == nil, "mkdir")
	tu.Must(t, os.WriteFile(path, []byte(body), mode) == nil, "write")
}

func read(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

func (r *rig) path(p string) string { return filepath.Join(r.home, p) }

func (r *rig) opts() Options {
	return Options{Settings: r.path(".config/claude-chatops-bot/config.jsonc"), NoServ: true}
}

// C1 regression: the real lark-cli lives in the shim directory (the default
// ~/.local/bin). The old installer found it, took it for the target and
// overwrote it with the shim. Now nothing is written and the error explains
// the way out.
func TestShimNeverOverwritesTheRealCLI(t *testing.T) {
	for _, dry := range []bool{true, false} {
		r := newRig(t, "darwin")
		real := r.path(".local/bin/lark-cli")
		writeFile(t, real, "#!/bin/sh\necho real lark-cli\n", 0o755)
		r.host.PATH = r.path(".local/bin") + ":/usr/bin:/bin"
		o := r.opts()
		o.Shim, o.DryRun = true, dry
		err := Install(o, r.host)
		tu.Mustf(t, err != nil && strings.Contains(err.Error(), "exactly where the shim would go") && strings.Contains(err.Error(), "--real-cli"), "dry=%v: %v", dry, err)
		fi, _ := os.Lstat(real)
		tu.Mustf(t, read(real) == "#!/bin/sh\necho real lark-cli\n" && fi.Mode().IsRegular(), "dry=%v: the real lark-cli changed", dry)
		tu.Must(t, !exists(o.Settings) && !exists(r.path(".local/bin/chatops-bot")) && len(r.calls) == 0, "nothing else was written")

		o.RealCLI = real // naming it explicitly does not help either
		err = Install(o, r.host)
		tu.Mustf(t, err != nil && strings.Contains(err.Error(), "exactly where the shim would go"), "explicit: %v", err)

		link := r.path("other/lark-cli") // another PATH entry that is only a link to it
		tu.Must(t, os.MkdirAll(filepath.Dir(link), 0o755) == nil && os.Symlink(real, link) == nil, "link")
		r.host.PATH = link[:len(link)-len("/lark-cli")] + ":" + r.host.PATH
		o.RealCLI = ""
		err = Install(o, r.host)
		tu.Mustf(t, err != nil && strings.Contains(err.Error(), "exactly where the shim would go"), "via link: %v", err)
		tu.Must(t, read(real) == "#!/bin/sh\necho real lark-cli\n", "still intact")
	}
}

func TestShimRefusesForeignFiles(t *testing.T) {
	r := newRig(t, "darwin")
	real := r.path("opt/lark/lark-cli")
	writeFile(t, real, "real", 0o755)
	foreign := r.path(".local/bin/lark-cli")
	writeFile(t, foreign, "someone else's wrapper", 0o755)
	r.host.PATH = r.path(".local/bin") + ":" + r.path("opt/lark")
	o := r.opts()
	o.Shim = true
	err := Install(o, r.host)
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "not written by chatops-bot"), "foreign: %v", err)
	tu.Must(t, read(foreign) == "someone else's wrapper", "foreign file kept")
}

func TestShimInstallAndReinstall(t *testing.T) {
	r := newRig(t, "darwin")
	real := r.path("opt/lark/lark-cli")
	writeFile(t, real, "real", 0o755)
	r.host.PATH = r.path(".local/bin") + ":" + r.path("opt/lark")
	o := r.opts()
	o.Shim = true
	tu.Mustf(t, Install(o, r.host) == nil, "install: %s", r.out.String())
	shim := r.path(".local/bin/lark-cli")
	bin := r.path(".local/bin/chatops-bot")
	target, _ := os.Readlink(shim)
	tu.Mustf(t, IsShim(shim) && target == bin && read(bin) == "new binary", "shim link: %s", target)
	si, err := ReadShimInfo(bin)
	tu.Mustf(t, err == nil && si.Target == real && si.Config == o.Settings, "shim record: %+v %v", si, err)
	tu.Must(t, read(o.Settings) == `{"chats": []}`, "settings template written")
	r.out.Reset()
	tu.Mustf(t, Install(o, r.host) == nil && strings.Contains(r.out.String(), "keeping the existing settings"), "reinstall over our own shim: %s", r.out.String())
	tu.Must(t, !strings.Contains(r.out.String(), "WARNING"), "shim leads PATH")

	r.host.PATH = r.path("opt/lark") + ":" + r.path(".local/bin")
	r.out.Reset()
	tu.Must(t, Install(o, r.host) == nil && strings.Contains(r.out.String(), "WARNING"), "shim behind the real one on PATH")

}

func TestShimRealCLIChecksAndUninstall(t *testing.T) {
	r := newRig(t, "darwin")
	real := r.path("opt/lark/lark-cli")
	writeFile(t, real, "real", 0o755)
	r.host.PATH = r.path(".local/bin") + ":" + r.path("opt/lark")
	o := r.opts()
	o.Shim = true
	tu.Mustf(t, Install(o, r.host) == nil, "install: %s", r.out.String())
	shim, bin := r.path(".local/bin/lark-cli"), r.path(".local/bin/chatops-bot")
	o.RealCLI = shim
	err := Install(o, r.host)
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "is a chatops-bot shim"), "shim as target: %v", err)
	o.RealCLI = r.path("opt/lark/missing")
	tu.Must(t, Install(o, r.host) != nil, "missing real cli")
	writeFile(t, r.path("opt/lark/plain"), "x", 0o644)
	o.RealCLI = r.path("opt/lark/plain")
	tu.Must(t, Install(o, r.host) != nil, "not executable")

	r.out.Reset()
	u := Options{Settings: o.Settings}
	tu.Mustf(t, Uninstall(u, r.host) == nil && !exists(shim) && !exists(bin) && !exists(ShimInfoPath(bin)) && exists(real), "uninstall: %s", r.out.String())
	writeFile(t, shim, "foreign", 0o755)
	r.out.Reset()
	tu.Must(t, Uninstall(u, r.host) == nil && read(shim) == "foreign" && strings.Contains(r.out.String(), "not a chatops-bot shim"), "foreign shim kept")
}

func TestShimWithoutAnyRealCLI(t *testing.T) {
	r := newRig(t, "darwin")
	o := r.opts()
	o.Shim = true
	err := Install(o, r.host)
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "no lark-cli found"), "none: %v", err)
	tu.Must(t, firstOnPath("") == "(none)", "empty PATH")
	tu.Must(t, findReal("::"+r.path("x"), "/s/lark-cli") == "", "empty entries skipped")
}

func TestDryRunWritesNothing(t *testing.T) {
	r := newRig(t, "darwin")
	o := r.opts()
	o.NoServ, o.DryRun = false, true
	tu.Mustf(t, Install(o, r.host) == nil, "dry run: %s", r.out.String())
	out := r.out.String()
	for _, want := range []string{"dry run", "would install the binary", "would write the settings template", "would create the empty secrets file",
		"would write the service definition " + r.path("Library/LaunchAgents/claude-chatops-bot.plist"), "would run launchctl bootstrap gui/501"} {
		tu.Mustf(t, strings.Contains(out, want), "missing %q in:\n%s", want, out)
	}
	entries, _ := os.ReadDir(r.home)
	tu.Mustf(t, len(entries) == 1 && entries[0].Name() == "build" && len(r.calls) == 0, "dry run touched %v / %v", entries, r.calls)
	tu.Must(t, Uninstall(Options{Settings: o.Settings, DryRun: true}, r.host) == nil && len(r.calls) == 0, "uninstall dry run")
}

func TestServiceLaunchd(t *testing.T) {
	r := newRig(t, "darwin")
	o := r.opts()
	o.NoServ, o.Label = false, "bot&co"
	tu.Mustf(t, Install(o, r.host) == nil, "install: %s", r.out.String())
	plist := read(r.path("Library/LaunchAgents/bot&co.plist"))
	tu.Mustf(t, strings.Contains(plist, "<string>bot&amp;co</string>") && strings.Contains(plist, "<string>"+r.path(".local/bin/chatops-bot")+"</string>") &&
		strings.Contains(plist, "CHATOPS_BOT_ENV_FILE") && !strings.Contains(plist, "/bin/sh"), "plist:\n%s", plist)
	tu.Mustf(t, strings.Join(r.calls, "|") == "launchctl bootout gui/501/bot&co|launchctl bootstrap gui/501 "+r.path("Library/LaunchAgents/bot&co.plist"), "calls %v", r.calls)
	tu.Must(t, Uninstall(Options{Settings: o.Settings, Label: "bot&co"}, r.host) == nil && !exists(r.path("Library/LaunchAgents/bot&co.plist")), "uninstall removes the agent")
}

func TestServiceSystemd(t *testing.T) {
	r := newRig(t, "linux")
	o := r.opts()
	o.NoServ, o.DataDir = false, r.path("data 100%")
	tu.Mustf(t, Install(o, r.host) == nil, "install: %s", r.out.String())
	unit := read(r.path(".config/systemd/user/claude-chatops-bot.service"))
	tu.Mustf(t, strings.Contains(unit, `ExecStart="`+r.path(".local/bin/chatops-bot")+`" -config "`) && strings.Contains(unit, "Environment=\"CHATOPS_BOT_ENV_FILE="), "unit:\n%s", unit)
	tu.Must(t, exists(r.path("data 100%/logs")), "data dir")
	tu.Mustf(t, strings.Join(r.calls, "|") == "systemctl --user disable --now claude-chatops-bot.service|systemctl --user daemon-reload|systemctl --user enable --now claude-chatops-bot.service", "calls %v", r.calls)
	tu.Must(t, funcs["quote"].(func(string) string)("a%b") == `"a%%b"`, "systemd specifier escaped")

	r.host.Run = func(string, ...string) error { return errors.New("no systemd") }
	err := Install(o, r.host)
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "no systemd") && strings.Contains(err.Error(), "daemon-reload"), "start failure: %v", err)
}

func TestSettingsSupplyDefaults(t *testing.T) {
	r := newRig(t, "darwin")
	o := r.opts()
	writeFile(t, o.Settings, `{"install": {"label": "from-settings", "bin_dir": "~/bin"}, "data_dir": "~/d"}`, 0o644)
	o.NoServ = false
	o.DryRun = true
	tu.Mustf(t, Install(o, r.host) == nil, "install: %s", r.out.String())
	out := r.out.String()
	tu.Mustf(t, strings.Contains(out, "from-settings.plist") && strings.Contains(out, r.path("bin/chatops-bot")) && strings.Contains(out, r.path("d/logs")), "settings used:\n%s", out)
}

func TestBinaryAndFailures(t *testing.T) {
	r := newRig(t, "darwin")
	o := r.opts()
	o.BinDir = filepath.Dir(r.host.Exe)
	tu.Mustf(t, Install(o, r.host) == nil && strings.Contains(r.out.String(), "binary already in place"), "same file: %s", r.out.String())
	r.host.Exe = r.path("missing")
	o.BinDir = ""
	tu.Must(t, Install(o, r.host) != nil, "unreadable binary")
	tu.Must(t, copyExecutable(r.path("build/chatops-bot"), "/dev/null/x") != nil, "unwritable destination")
	tu.Must(t, writeNew("/dev/null/x/y", nil) != nil && writeNew(r.path("build/chatops-bot"), nil) != nil, "writeNew never replaces")
	o.NoServ = false
	r.host.GOOS = "plan9"
	tu.Must(t, Uninstall(o, r.host) == nil, "uninstall without a service manager")
}

func TestShimInfo(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "chatops-bot")
	_, err := ReadShimInfo(bin)
	tu.Must(t, err != nil, "missing")
	writeFile(t, ShimInfoPath(bin), "{", 0o600)
	_, err = ReadShimInfo(bin)
	tu.Must(t, err != nil, "bad json")
	raw, _ := json.Marshal(ShimInfo{Config: "c"})
	writeFile(t, ShimInfoPath(bin), string(raw), 0o600)
	_, err = ReadShimInfo(bin)
	tu.Must(t, err != nil && strings.Contains(err.Error(), "no target"), "no target")
	tu.Must(t, !IsShim(filepath.Join(dir, "nothing")) && !IsShim(ShimInfoPath(bin)), "IsShim")
}

func TestCurrentHost(t *testing.T) {
	h, err := CurrentHost("darwin", &bytes.Buffer{}, nil)
	tu.Must(t, err == nil && h.Exe != "" && h.Run != nil && h.UID == os.Getuid(), "current host")
	tu.Must(t, runCommand("true") == nil, "ok command")
	err = runCommand("sh", "-c", "echo oops >&2; exit 3")
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "oops"), "output in error: %v", err)
	_, err = render("missing.tmpl", unitData{})
	tu.Must(t, err != nil, "missing template")
}

// Relative flag values are stored as absolute paths: the shim and the
// service run from other directories.
func TestRelativePathsBecomeAbsolute(t *testing.T) {
	r := newRig(t, "darwin")
	writeFile(t, r.path("opt/lark-cli"), "real", 0o755)
	wd, _ := os.Getwd()
	tu.Must(t, os.Chdir(r.home) == nil, "chdir")
	defer func() { _ = os.Chdir(wd) }()
	o := Options{Settings: "cfg.jsonc", BinDir: "bin", ShimDir: "bin", RealCLI: "opt/lark-cli", Shim: true, NoServ: true}
	tu.Mustf(t, Install(o, r.host) == nil, "install: %s", r.out.String())
	home, _ := filepath.EvalSymlinks(r.home)
	si, err := ReadShimInfo(filepath.Join(r.home, "bin", "chatops-bot"))
	tu.Mustf(t, err == nil && filepath.IsAbs(si.Target) && filepath.IsAbs(si.Config) && strings.HasSuffix(si.Target, "/opt/lark-cli"), "record: %+v %v (%s)", si, err, home)
}
