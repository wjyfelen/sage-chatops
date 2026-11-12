// Package install registers chatops-bot as a per-user service (launchd on
// macOS, systemd --user on Linux) and can put a lark-cli shim in front of the
// real lark-cli. Every change is collected into a plan before anything is
// touched, so a dry run prints exactly what a real run would do, and checks
// that must stop the installation run before the first write.
package install

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// BinaryName is the file name of the installed binary.
const BinaryName = "chatops-bot"

// Options are the command-line choices. Empty values fall back to the
// "install" and "data_dir" keys of the settings file, then to the defaults.
type Options struct {
	Settings string // settings file (the global -config value)
	Label    string // service name
	BinDir   string
	ShimDir  string
	EnvFile  string
	DataDir  string
	RealCLI  string // the real lark-cli, when it cannot be found on PATH
	Shim     bool
	NoServ   bool
	DryRun   bool
}

// Host is what the installer needs from the machine; tests replace it.
type Host struct {
	GOOS    string
	UID     int
	PATH    string
	Exe     string                                  // running binary, copied into BinDir
	Run     func(name string, args ...string) error // service manager calls
	Out     io.Writer
	Example []byte // settings template written when no settings file exists
}

// CurrentHost describes this machine.
func CurrentHost(goos string, out io.Writer, example []byte) (Host, error) {
	exe, err := os.Executable()
	if err != nil {
		return Host{}, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return Host{GOOS: goos, UID: os.Getuid(), PATH: os.Getenv("PATH"), Exe: exe, Run: runCommand, Out: out, Example: example}, nil
}

func runCommand(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// resolve fills empty options from the settings file and the defaults and
// expands "~/".
func (o Options) resolve() Options {
	c := config.Defaults()
	if loaded, err := config.LoadLoose(o.Settings); err == nil {
		c = loaded
	}
	for _, f := range []struct {
		p *string
		v string
	}{
		{&o.Label, c.Install.Label}, {&o.BinDir, c.Install.BinDir}, {&o.ShimDir, c.Install.ShimDir},
		{&o.EnvFile, c.Install.EnvFile}, {&o.DataDir, c.DataDir},
	} {
		if *f.p == "" {
			*f.p = f.v
		}
	}
	// Paths end up in the service definition and the shim record, which are
	// used from other working directories, so they are made absolute.
	for _, p := range []*string{&o.BinDir, &o.ShimDir, &o.EnvFile, &o.DataDir, &o.Settings, &o.RealCLI} {
		if *p != "" {
			*p = absolute(config.ExpandHome(*p))
		}
	}
	return o
}

func absolute(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

func (o Options) binary() string { return filepath.Join(o.BinDir, BinaryName) }

// step is one change of a plan.
type step struct {
	what string
	do   func() error
}

type plan struct {
	steps []step
	notes []string
}

func (p *plan) add(what string, do func() error) { p.steps = append(p.steps, step{what, do}) }
func (p *plan) note(format string, a ...any)     { p.notes = append(p.notes, fmt.Sprintf(format, a...)) }

// execute runs (or, for a dry run, only lists) the steps, then the notes.
func (p *plan) execute(title string, dry bool, out io.Writer) error {
	if dry {
		title += " (dry run: nothing is changed)"
	}
	fmt.Fprintln(out, title)
	for _, s := range p.steps {
		if dry {
			fmt.Fprintf(out, "  would %s\n", s.what)
			continue
		}
		if err := s.do(); err != nil {
			return fmt.Errorf("%s: %w", s.what, err)
		}
		fmt.Fprintf(out, "  ✓ %s\n", s.what)
	}
	for _, n := range p.notes {
		fmt.Fprintf(out, "  · %s\n", n)
	}
	return nil
}

// Install installs the running binary, the settings and secrets files, the
// data directory, optionally the lark-cli shim, and the service.
func Install(opts Options, h Host) error {
	o := opts.resolve()
	p := &plan{}
	planBinary(p, o, h)
	planFiles(p, o, h)
	if o.Shim {
		if err := planShim(p, o, h); err != nil {
			return err
		}
	} else {
		p.note("lark-cli shim skipped (add --shim to queue terminal and agent lark-cli calls behind the daemon's lock)")
	}
	if err := planService(p, o, h); err != nil {
		return err
	}
	p.note("next: fill in %s and %s, then run `%s -config %s doctor`", o.Settings, o.EnvFile, o.binary(), o.Settings)
	return p.execute("chatops-bot install", o.DryRun, h.Out)
}

func planBinary(p *plan, o Options, h Host) {
	dest := o.binary()
	if sameFile(h.Exe, dest) {
		p.note("binary already in place: %s", dest)
		return
	}
	p.add(fmt.Sprintf("install the binary %s -> %s", h.Exe, dest), func() error { return copyExecutable(h.Exe, dest) })
}

func copyExecutable(src, dest string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".new"
	if err := os.WriteFile(tmp, raw, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

// planFiles creates the settings and secrets files once (never overwriting
// them) and the data directory.
func planFiles(p *plan, o Options, h Host) {
	if exists(o.Settings) {
		p.note("keeping the existing settings: %s", o.Settings)
	} else {
		p.add("write the settings template to "+o.Settings+" (replace every <placeholder> in it)",
			func() error { return writeNew(o.Settings, h.Example) })
	}
	if exists(o.EnvFile) {
		p.note("keeping the existing secrets file: %s", o.EnvFile)
	} else {
		header := []byte("# One KEY=VALUE per line; the settings refer to them as \"env:KEY\".\n")
		p.add("create the empty secrets file "+o.EnvFile, func() error { return writeNew(o.EnvFile, header) })
	}
	p.add("restrict the settings and secrets files to mode 600", func() error {
		return errors.Join(os.Chmod(o.Settings, 0o600), os.Chmod(o.EnvFile, 0o600))
	})
	logs := filepath.Join(o.DataDir, "logs")
	p.add("create "+logs+" (data directory mode 700)", func() error {
		if err := os.MkdirAll(logs, 0o700); err != nil {
			return err
		}
		return os.Chmod(o.DataDir, 0o700)
	})
}

// writeNew creates path with data; it never replaces an existing file.
func writeNew(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func sameFile(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}
