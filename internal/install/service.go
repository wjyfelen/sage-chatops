package install

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
)

// unitData fills the service templates.
type unitData struct {
	Label, Binary, Settings, EnvFile, DataDir, Path string
}

var funcs = template.FuncMap{
	"xml": func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	},
	// quote produces a systemd double-quoted word; "%" starts a specifier there.
	"quote": func(s string) string { return strconv.Quote(strings.ReplaceAll(s, "%", "%%")) },
}

func render(name string, d unitData) ([]byte, error) {
	t, err := template.New(name).Funcs(funcs).ParseFS(templateFS, "templates/"+name)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// servicePath puts the shim and binary directories ahead of the usual
// system locations.
func servicePath(o Options) string {
	var out []string
	seen := map[string]bool{}
	for _, d := range []string{o.ShimDir, o.BinDir, "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin"} {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return strings.Join(out, ":")
}

// serviceKind is how one operating system registers a user service.
type serviceKind struct {
	template string
	file     func(label string) string
	start    func(label, file string, uid int) [][]string
	stop     func(label string, uid int) [][]string
	hints    func(label string, uid int) []string
}

var services = map[string]serviceKind{
	"darwin": {
		template: "launchd.plist.tmpl",
		file:     func(l string) string { return config.ExpandHome("~/Library/LaunchAgents/" + l + ".plist") },
		start: func(l, f string, uid int) [][]string {
			return [][]string{{"launchctl", "bootstrap", fmt.Sprintf("gui/%d", uid), f}}
		},
		stop: func(l string, uid int) [][]string {
			return [][]string{{"launchctl", "bootout", fmt.Sprintf("gui/%d/%s", uid, l)}}
		},
		hints: func(l string, uid int) []string {
			return []string{fmt.Sprintf("restart: launchctl kickstart -k gui/%d/%s", uid, l)}
		},
	},
	"linux": {
		template: "systemd.service.tmpl",
		file:     func(l string) string { return config.ExpandHome("~/.config/systemd/user/" + l + ".service") },
		start: func(l, _ string, _ int) [][]string {
			return [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "--now", l + ".service"}}
		},
		stop: func(l string, _ int) [][]string {
			return [][]string{{"systemctl", "--user", "disable", "--now", l + ".service"}}
		},
		hints: func(l string, _ int) []string {
			return []string{"restart: systemctl --user restart " + l, "keep it running after logout: loginctl enable-linger $USER"}
		},
	},
}

func planService(p *plan, o Options, h Host) error {
	if o.NoServ {
		p.note("service skipped (--no-service); run in the foreground with: %s -config %s run", o.binary(), o.Settings)
		return nil
	}
	k, ok := services[h.GOOS]
	if !ok {
		return fmt.Errorf("no service support for %s; use --no-service", h.GOOS)
	}
	unit, err := render(k.template, unitData{Label: o.Label, Binary: o.binary(), Settings: o.Settings,
		EnvFile: o.EnvFile, DataDir: o.DataDir, Path: servicePath(o)})
	if err != nil {
		return err
	}
	file := k.file(o.Label)
	p.add("write the service definition "+file, func() error {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		return os.WriteFile(file, unit, 0o644)
	})
	addCalls(p, h, k.stop(o.Label, h.UID), true)
	addCalls(p, h, k.start(o.Label, file, h.UID), false)
	for _, hint := range k.hints(o.Label, h.UID) {
		p.note("%s", hint)
	}
	p.note("logs: %s", filepath.Join(o.DataDir, "logs"))
	return nil
}

// addCalls adds one step per service-manager call; failures of tolerant
// calls (stopping a service that is not loaded) are ignored.
func addCalls(p *plan, h Host, calls [][]string, tolerant bool) {
	for _, c := range calls {
		what := "run " + strings.Join(c, " ")
		if tolerant {
			what += " (if loaded)"
		}
		p.add(what, func() error {
			err := h.Run(c[0], c[1:]...)
			if tolerant {
				return nil
			}
			return err
		})
	}
}

// Uninstall stops and removes the service, the shim (only one written by
// install) and the binary. Settings, secrets and data stay.
func Uninstall(opts Options, h Host) error {
	o := opts.resolve()
	p := &plan{}
	if k, ok := services[h.GOOS]; ok {
		addCalls(p, h, k.stop(o.Label, h.UID), true)
		if file := k.file(o.Label); exists(file) {
			p.add("remove "+file, func() error { return os.Remove(file) })
		}
	}
	shim := filepath.Join(o.ShimDir, ShimName)
	if IsShim(shim) {
		p.add("remove the lark-cli shim "+shim, func() error { return os.Remove(shim) })
	} else if exists(shim) {
		p.note("left %s alone: it is not a chatops-bot shim", shim)
	}
	for _, f := range []string{ShimInfoPath(o.binary()), o.binary()} {
		if exists(f) {
			p.add("remove "+f, func() error { return os.Remove(f) })
		}
	}
	p.note("settings, secrets and %s were kept", o.DataDir)
	return p.execute("chatops-bot uninstall", o.DryRun, h.Out)
}
