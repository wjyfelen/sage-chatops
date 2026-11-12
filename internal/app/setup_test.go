package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	"github.com/wjyfelen/claude-chatops-bot/internal/install"
	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

// settingsWithEnvHook writes settings whose webhook is an env: reference and
// whose secrets file is secrets.env next to them.
func settingsWithEnvHook(t *testing.T, s *sandbox) (file, secrets string) {
	t.Helper()
	secrets = filepath.Join(s.dir, "secrets.env")
	body := fmt.Sprintf(`{
  "bots": [{"name": "b", "member_id": "m_bot", "webhook": "env:TEST_CHATOPS_HOOK"}],
  "chats": [{"name": "main", "group_id": "g_t", "bot": "b"}],
  "claude": {"cwd": %q},
  "data_dir": %q,
  "install": {"env_file": %q},
}`, s.dir, filepath.Join(s.dir, "data"), secrets)
	file = filepath.Join(s.dir, "env.jsonc")
	tu.Must(t, os.WriteFile(file, []byte(body), 0o600) == nil, "write")
	return file, secrets
}

// C2: status (and every other config-reading command) loads install.env_file.
func TestMainLoadsSecretsFile(t *testing.T) {
	s := newSandbox(t, true, true)
	file, secrets := settingsWithEnvHook(t, s)
	t.Setenv("TEST_CHATOPS_HOOK", "")
	os.Unsetenv("TEST_CHATOPS_HOOK")
	code, _, errOut := cli("-config", file, "status")
	tu.Mustf(t, code == 1 && strings.Contains(errOut, "TEST_CHATOPS_HOOK"), "no secrets file yet: %d %s", code, errOut)
	tu.Must(t, os.WriteFile(secrets, []byte("TEST_CHATOPS_HOOK=https://hook.invalid/x\n"), 0o600) == nil, "write secrets")
	code, out, errOut := cli("-config", file, "status")
	tu.Mustf(t, code == 0 && strings.Contains(out, "chat main"), "secrets loaded: %d %s", code, errOut)

	os.Unsetenv("TEST_CHATOPS_HOOK")
	other := filepath.Join(s.dir, "other.env")
	_ = os.WriteFile(other, []byte("not a pair\n"), 0o600)
	t.Setenv(config.EnvSecrets, other)
	code, _, errOut = cli("-config", file, "status")
	tu.Mustf(t, code == 1 && strings.Contains(errOut, "secrets:"), "malformed secrets file: %s", errOut)
}

// C5: an empty or missing settings file points at the template and install.
func TestSettingsHints(t *testing.T) {
	s := newSandbox(t, true, true)
	empty := filepath.Join(s.dir, "empty.jsonc")
	for _, body := range []string{"", "{}"} {
		_ = os.WriteFile(empty, []byte(body), 0o600)
		code, _, errOut := cli("-config", empty, "doctor")
		tu.Mustf(t, code == 1 && strings.Contains(errOut, "config.example.jsonc") && strings.Contains(errOut, "chatops-bot install"), "hint for %q: %s", body, errOut)
	}
	code, _, errOut := cli("-config", filepath.Join(s.dir, "missing.jsonc"), "status")
	tu.Mustf(t, code == 1 && strings.Contains(errOut, "hint:"), "hint for a missing file: %s", errOut)
	raw, _ := os.ReadFile("../../config.example.jsonc")
	tmpl := filepath.Join(s.dir, "template.jsonc")
	_ = os.WriteFile(tmpl, raw, 0o600)
	code, _, errOut = cli("-config", tmpl, "doctor")
	tu.Mustf(t, code == 1 && strings.Contains(errOut, "bots[0].member_id") && !strings.Contains(errOut, "hint:"), "placeholders reported: %s", errOut)
}

type listReader struct {
	msgs []im.Message
	err  error
	n    int
}

func (r *listReader) Recent(context.Context, string, int64) ([]im.Message, error) { return nil, nil }
func (r *listReader) Earlier(_ context.Context, _ string, _ int64, n int) ([]im.Message, error) {
	r.n = n
	return r.msgs, r.err
}
func (r *listReader) Thread(context.Context, string) ([]im.Message, error) { return nil, nil }
func (r *listReader) FetchImage(context.Context, string, string, string) (string, error) {
	return "", nil
}

// B7: ids prints sender and mention ids.
func TestIDs(t *testing.T) {
	r := &listReader{msgs: []im.Message{
		{SenderID: "u_2", Text: strings.Repeat("long text ", 20), CreateMs: 2000,
			Mentions: []im.Mention{{ID: "b_1", Name: "helper"}, {ID: "u_3"}}},
		{SenderID: "u_1", SenderName: "Ann", SenderIsBot: true, Text: "first"},
	}}
	var o, e bytes.Buffer
	tu.Must(t, listIDs(context.Background(), r, "g", 7, &o, &e) == 0 && r.n == 7, "list")
	out := o.String()
	tu.Mustf(t, strings.Index(out, "u_1 (Ann)  [bot]") < strings.Index(out, "u_2") && strings.Contains(out, "@     b_1 (helper)") &&
		strings.Contains(out, "@     u_3\n") && strings.Contains(out, "…") && strings.Contains(out, "(no time)"), "output:\n%s", out)
	r.err = errors.New("denied")
	tu.Must(t, listIDs(context.Background(), r, "g", 7, &o, &e) == 1 && strings.Contains(e.String(), "denied"), "read error")

	s := newSandbox(t, true, true)
	code, out, _ := cli("-config", s.file, "ids", "g_t", "5")
	tu.Mustf(t, code == 0 && strings.Contains(out, "0 messages in g_t"), "ids via Main: %d %s", code, out)
	for _, bad := range [][]string{{"ids"}, {"ids", "g", "0"}, {"ids", "g", "x"}, {"ids", "g", "51"}, {"ids", "a", "1", "b"}} {
		code, _, _ = cli(append([]string{"-config", s.file}, bad...)...)
		tu.Mustf(t, code == 2, "usage for %v", bad)
	}
	t.Setenv("PATH", t.TempDir()) // no lark-cli: defaults are used and the read fails
	code, _, errOut := cli("-config", filepath.Join(s.dir, "missing.jsonc"), "ids", "g")
	tu.Mustf(t, code == 1 && strings.Contains(errOut, "ids:"), "defaults without lark-cli: %s", errOut)
	nope := filepath.Join(s.dir, "nope.jsonc")
	_ = os.WriteFile(nope, []byte(`{"im":{"adapter":"nope"}}`), 0o600)
	code, _, _ = cli("-config", nope, "ids", "g")
	tu.Must(t, code == 1, "unknown adapter")
}

func fakeHost(t *testing.T, goos string, calls *[]string) func(io.Writer) (install.Host, error) {
	exe := filepath.Join(t.TempDir(), "chatops-bot-build")
	_ = os.WriteFile(exe, []byte("binary"), 0o755)
	return func(out io.Writer) (install.Host, error) {
		return install.Host{GOOS: goos, UID: 501, PATH: "", Exe: exe, Out: out, Example: []byte("{}"),
			Run: func(name string, args ...string) error {
				*calls = append(*calls, name+" "+strings.Join(args, " "))
				return nil
			}}, nil
	}
}

func TestSetupCommands(t *testing.T) {
	s := newSandbox(t, true, true)
	var calls []string
	saved := hostFor
	defer func() { hostFor = saved }()
	hostFor = fakeHost(t, "darwin", &calls)
	settings := filepath.Join(s.dir, "fresh", "config.jsonc")
	code, out, errOut := cli("-config", settings, "install", "--dry-run")
	tu.Mustf(t, code == 0 && strings.Contains(out, "dry run") && strings.Contains(out, "would run launchctl bootstrap gui/501"), "dry run: %s %s", out, errOut)
	_, err := os.Stat(settings)
	tu.Must(t, errors.Is(err, os.ErrNotExist) && len(calls) == 0, "dry run changes nothing")
	code, out, _ = cli("-config", settings, "install", "--no-service", "--bin", filepath.Join(s.dir, "bin"))
	tu.Mustf(t, code == 0 && strings.Contains(out, "✓ install the binary"), "install: %s", out)
	code, out, _ = cli("-config", settings, "uninstall", "--bin", filepath.Join(s.dir, "bin"))
	tu.Mustf(t, code == 0 && strings.Contains(out, "✓ remove "+filepath.Join(s.dir, "bin", "chatops-bot")), "uninstall: %s", out)
	code, _, _ = cli("-config", settings, "install", "--frobnicate")
	tu.Must(t, code == 2, "bad flag")
	code, _, _ = cli("-config", settings, "uninstall", "extra")
	tu.Must(t, code == 2, "stray argument")
}

func TestSetupFailures(t *testing.T) {
	s := newSandbox(t, true, true)
	var calls []string
	saved := hostFor
	defer func() { hostFor = saved }()
	settings := filepath.Join(s.dir, "fresh", "config.jsonc")
	hostFor = fakeHost(t, "plan9", &calls)
	code, _, errOut := cli("-config", settings, "install")
	tu.Mustf(t, code == 1 && strings.Contains(errOut, "no service support"), "unsupported os: %s", errOut)
	hostFor = func(io.Writer) (install.Host, error) { return install.Host{}, errors.New("no host") }
	code, _, errOut = cli("-config", settings, "install")
	tu.Must(t, code == 1 && strings.Contains(errOut, "no host"), "host error")
	saved2 := hostFor
	hostFor = saved
	h, err := hostFor(io.Discard)
	tu.Must(t, err == nil && h.Exe != "" && len(h.Example) > 0, "real host description")
	tu.Must(t, h.Run("true") == nil && h.Run("false") != nil, "real command runner")
	hostFor = saved2
}

// The binary started as lark-cli runs the real lark-cli from the shim record.
func TestStartAsShim(t *testing.T) {
	s := newSandbox(t, true, true)
	real := filepath.Join(s.dir, "real-cli")
	script(t, real, `echo "real:$*"`)
	var o, e bytes.Buffer
	tu.Must(t, Start("/x/chatops-bot", []string{"version"}, nil, &o, &e) == 0, "normal start")
	code := Start("/somewhere/lark-cli", []string{"a"}, nil, &o, &e)
	tu.Mustf(t, code == 127 && strings.Contains(e.String(), "install --shim"), "no shim record: %s", e.String())
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	raw, _ := json.Marshal(install.ShimInfo{Target: real, Config: s.file})
	tu.Must(t, os.WriteFile(install.ShimInfoPath(exe), raw, 0o600) == nil, "write shim record")
	defer os.Remove(install.ShimInfoPath(exe))
	o.Reset()
	code = Start("lark-cli", []string{"im", "x"}, strings.NewReader(""), &o, &e)
	tu.Mustf(t, code == 0 && strings.Contains(o.String(), "real:im x"), "shim ran the real cli: %d %s", code, o.String())
	e.Reset()
	tu.Must(t, Guard(s.file, exe, nil, nil, &o, &e) == 127 && strings.Contains(e.String(), "this program"), "a guard never runs itself")
}
