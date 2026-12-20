package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tu "github.com/wjyfelen/sage-chatops/internal/testutil"
)

const sample = `{
  // test settings
  "bots": [
    {"name": "b1", "member_id": "m-bot", "webhook": "env:TEST_BOT_HOOK"},
    {"name": "b2", "member_id": "m-bot2", "webhook": "https://hook.invalid/2", "signing_key": "env:TEST_BOT_KEY"},
  ],
  "chats": [
    {"name": "one", "group_id": "g1", "bot": "b1"}, // first chat
    {"name": "two", "group_id": "g2", "bot": "b2", "cwd": "/tmp/other", "askers": ["m-a"], "approvers": ["m-dev"], "profile": "alt"},
  ],
  "claude": {"cwd": "/tmp/wd", "home": "/h", "model": "base-model",
    "profiles": [{"name": "alt", "home": "/h2", "model": "alt-model"}, {"name": "bare"}]},
}`

func setEnv(t *testing.T) {
	t.Setenv("TEST_BOT_HOOK", "https://hook.invalid/1")
	t.Setenv("TEST_BOT_KEY", "k3y")
}

func TestParseResolvesChats(t *testing.T) {
	setEnv(t)
	c, err := Parse([]byte(sample))
	tu.Must(t, err == nil, err)
	chs := c.ResolvedChats()
	one, two := chs[0], chs[1]
	tu.Mustf(t, one.Webhook == "https://hook.invalid/1" && one.MemberID == "m-bot" && one.Cwd == "/tmp/wd", "one: %+v", one)
	tu.Mustf(t, one.Launch == Launch{Home: "/h", Exec: "claude", Model: "base-model"}, "one launch: %+v", one.Launch)
	tu.Mustf(t, two.SigningKey == "k3y" && two.Cwd == "/tmp/other" && two.Askers[0] == "m-a" && two.Approvers[0] == "m-dev", "two: %+v", two)
	tu.Mustf(t, two.Launch == Launch{Profile: "alt", Home: "/h2", Exec: "claude", Model: "alt-model"}, "two launch: %+v", two.Launch)
	bare, ok := c.LaunchFor("bare")
	tu.Must(t, ok && bare.Home == "/h" && bare.Model == "base-model", "empty profile fields fall back")
	_, ok = c.LaunchFor("nope")
	tu.Must(t, !ok, "unknown profile")
}

func TestDefaultsAreNeutral(t *testing.T) {
	setEnv(t)
	c, err := Parse([]byte(sample))
	tu.Must(t, err == nil, err)
	tu.Must(t, c.Limits.PollSec == 8 && c.Limits.AnswerTimeout == 900 && c.Limits.ContextCap == 12, "numeric defaults")
	tu.Must(t, reflect.DeepEqual(c.Limits.ProgressAt, DefaultProgressAt) && reflect.DeepEqual(c.Limits.ThreadRetryGaps, DefaultThreadRetryGaps), "list defaults")
	tu.Must(t, c.Approval.Marker == DefaultMarker && len(c.Approval.Approve) == 0 && len(c.Commands.Abort) == 0 && c.Commands.Profile == "", "no chat keywords by default")
	tu.Must(t, c.IM.ThreadLink == "" && *c.IM.KeepFresh && strings.HasSuffix(c.IM.LockFile, "im-cli.lock"), "im defaults")
	tu.Mustf(t, !c.IM.Events.Enabled && c.IM.Events.ReconcileSec == 300 && c.IM.Events.ReconcileWindowSec == 1800 &&
		c.IM.Events.RetrySec == 5, "event defaults: %+v", c.IM.Events)
	tu.Must(t, c.Texts.Progress != "" && c.Texts.ProfileError != "", "texts filled")
}

func TestEventsConfig(t *testing.T) {
	base := `{"bots":[{"name":"b","member_id":"m"}],"chats":[{"name":"c","group_id":"g","bot":"b"}],
		"claude":{"cwd":"/w"}%s}`
	// With events on, a bot may have no webhook: the app bot sends instead.
	c, err := Parse([]byte(fmt.Sprintf(base, `,"im":{"events":{"enabled":true}}`)))
	tu.Must(t, err == nil, err)
	tu.Mustf(t, c.IM.Events.ReconcileSec == 300 && c.IM.Events.ReconcileWindowSec == 1800 && c.IM.Events.RetrySec == 5 &&
		len(c.IM.Ops["event_consume"]) > 0 && len(c.IM.Ops["read_window"]) > 0 &&
		len(c.IM.Ops["send_card"]) > 0 && len(c.IM.Ops["send_text"]) > 0,
		"events defaults/ops: %+v", c.IM)
	// Without events a webhook is still required.
	_, err = Parse([]byte(fmt.Sprintf(base, "")))
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "webhook"), "webhook must be required: %v", err)
	// Enabling the stream without its command, or dropping the app-bot send
	// operations, is rejected before start-up.
	_, err = Parse([]byte(fmt.Sprintf(base, `,"im":{"events":{"enabled":true},"ops":{"event_consume":[]}}`)))
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "event_consume"), "empty event op: %v", err)
	_, err = Parse([]byte(fmt.Sprintf(base, `,"im":{"events":{"enabled":true},"ops":{"send_card":[]}}`)))
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "send_card"), "empty send op: %v", err)
}

func TestEmptyDeploymentValues(t *testing.T) {
	empty := &Config{}
	empty.fill()
	tu.Must(t, empty.Claude.Home == "" && empty.Claude.Model == "" && empty.Claude.Cwd == "", "deployment values stay empty")
}

func TestFromEnv(t *testing.T) {
	os.Unsetenv("TEST_BOT_HOOK")
	t.Setenv("TEST_BOT_KEY", "x")
	_, err := Parse([]byte(sample))
	tu.Mustf(t, err != nil && strings.Contains(err.Error(), "TEST_BOT_HOOK"), "missing env: %v", err)
	v, err := FromEnv("plain")
	tu.Must(t, err == nil && v == "plain", "plain value")
}

func TestValidate(t *testing.T) {
	_, err := Parse([]byte(`{"bots":[{}],"chats":[{"bot":"ghost","profile":"p","approvers":["m-ok"," "]}],"outbound":{"on_error":"maybe"}}`))
	for _, want := range []string{"bots[0]: name", "member_id", "webhook", "chats[0]: name", "group_id", `bot "ghost"`, "cwd is required", `profile "p"`, "on_error", "chats[0].approvers[1]: empty member id"} {
		tu.Mustf(t, err != nil && strings.Contains(err.Error(), want), "missing %q in %v", want, err)
	}
	_, err = Parse([]byte(`{"log":{"level":"info"}}`))
	tu.Must(t, err != nil && strings.Contains(err.Error(), "at least one chat"), "no chats")
	for _, empty := range []string{"", "  \n// only a comment\n", "{}", "{ /* nothing */ }"} {
		_, err = Parse([]byte(empty))
		tu.Mustf(t, errors.Is(err, ErrEmpty), "empty %q: %v", empty, err)
	}
	_, err = Parse([]byte(`{`))
	tu.Must(t, err != nil, "syntax error")
}

func TestSecretsAndTemplates(t *testing.T) {
	base := `{"bots":[{"name":"b","member_id":"m","webhook":"https://hook.invalid/x"%s}],
	 "chats":[{"name":"c","group_id":"g","bot":"b"}],"claude":{"cwd":"/w"%s}%s}`
	_, err := Parse([]byte(fmt.Sprintf(base, `,"signing_key":"plain"`, "", "")))
	tu.Must(t, err != nil && strings.Contains(err.Error(), "env:"), "plain signing key rejected", err)
	c, err := Parse([]byte(fmt.Sprintf(base, "", "", `,"im":{"ops":{"whoami":["auth","status","--x"]}}`)))
	tu.Must(t, err == nil && len(c.IM.Ops["whoami"]) == 3 && len(c.IM.Ops["read_recent"]) > 0, "ops merge over defaults", err)
	bad := []string{
		`,"claude":{"argv":["{nope}"]}`, `,"claude":{"env":{"X":"{nope}"}}`,
		`,"im":{"ops":{"bogus":["x"]}}`, `,"im":{"ops":{"read_thread":["{group_id}"]}}`,
		`,"outbound":{"argv":["f","{title}"]}`, `,"alert":{"argv":["a","{prompt}"]}`, `,"im":{"thread_link":"{prompt}"}`,
	}
	for _, b := range bad {
		claudeExtra, extra := "", b
		if strings.HasPrefix(b, `,"claude"`) {
			claudeExtra, extra = ","+strings.TrimSuffix(strings.TrimPrefix(b, `,"claude":{`), "}"), ""
		}
		_, err := Parse([]byte(fmt.Sprintf(base, "", claudeExtra, extra)))
		tu.Mustf(t, err != nil, "want template error for %s", b)
	}
}

func TestSetProfilePersists(t *testing.T) {
	setEnv(t)
	p := filepath.Join(t.TempDir(), "config.jsonc")
	tu.Must(t, os.WriteFile(p, []byte(sample), 0o600) == nil, "write")
	c, err := Load(p)
	tu.Must(t, err == nil, err)
	tu.Must(t, c.SetProfile(0, "alt") == nil, "set profile")
	tu.Must(t, c.ResolvedChats()[0].Launch.Model == "alt-model", "in memory")
	raw, _ := os.ReadFile(p)
	tu.Must(t, strings.Contains(string(raw), "// first chat") && strings.Contains(string(raw), `"profile": "alt"`), "comment-preserving write", string(raw))
	c2, err := Load(p)
	tu.Must(t, err == nil && c2.ResolvedChats()[0].Launch.Profile == "alt", "persisted", err)
	tu.Must(t, c2.SetProfile(9, "x") != nil, "bad index")
	c2.Path = filepath.Join(t.TempDir(), "gone.jsonc")
	tu.Must(t, c2.SetProfile(0, "bare") != nil, "write error")
	_, err = Load(filepath.Join(t.TempDir(), "none"))
	tu.Must(t, err != nil, "missing file")
	bad := filepath.Join(t.TempDir(), "bad.jsonc")
	_ = os.WriteFile(bad, []byte(`{"chats":[]}`), 0o600)
	_, err = Load(bad)
	tu.Must(t, err != nil, "invalid file")
}

func TestPathsAndFill(t *testing.T) {
	t.Setenv(EnvPath, "/x/y.jsonc")
	tu.Must(t, DefaultPath() == "/x/y.jsonc", "env override")
	t.Setenv(EnvPath, "")
	tu.Must(t, !strings.HasPrefix(DefaultPath(), "~") && ExpandHome("/abs") == "/abs", "expand")
	tu.Must(t, Fill("a {x} {y} {z}", "x", "1", "y", "2") == "a 1 2 {z}", "fill")
}

func TestExamplePlaceholdersAreRejected(t *testing.T) {
	raw, err := os.ReadFile("../../config.example.jsonc")
	tu.Must(t, err == nil, err)
	_, err = Parse(raw)
	for _, key := range []string{"bots[0].member_id", "bots[0].webhook", "chats[0].group_id", "claude.cwd"} {
		tu.Mustf(t, err != nil && strings.Contains(err.Error(), key+": "), "placeholder %s not reported: %v", key, err)
	}
	filled := strings.NewReplacer("<bot-member-id>", "m", "<webhook URL, or env:VARIABLE>", "https://hook.invalid/x",
		"<bot-name>", "b", "<chat-name>", "c", "<group-chat-id>", "g", "<absolute path of the working directory>", "/w").Replace(string(raw))
	c, err := Parse([]byte(filled))
	tu.Must(t, err == nil, err)
	tu.Must(t, c.Claude.Home == "" && c.Claude.Model == "" && c.IM.ThreadLink == "" && c.Commands.Profile == "", "deployment values empty")
	tu.Must(t, c.Texts.RelayLabel == "" && c.Texts.RelayFooter == "", "replies carry no attribution by default")
	l, err := LoadLoose("../../config.example.jsonc")
	tu.Must(t, err == nil && l.Install.Label == DefaultLabel, err)
	_, err = LoadLoose("/nonexistent")
	tu.Must(t, err != nil, "missing")
	p := filepath.Join(t.TempDir(), "bad.jsonc")
	_ = os.WriteFile(p, []byte("{"), 0o600)
	_, err = LoadLoose(p)
	tu.Must(t, err != nil, "bad json")
}

// The example must mention every key of the schema, nested ones included.
func TestExampleListsEveryKey(t *testing.T) {
	raw, err := os.ReadFile("../../config.example.jsonc")
	tu.Must(t, err == nil, err)
	for _, key := range schemaKeys(reflect.TypeOf(Config{})) {
		tu.Mustf(t, strings.Contains(string(raw), `"`+key+`"`), "config.example.jsonc misses %q", key)
	}
}

func schemaKeys(typ reflect.Type) []string {
	var out []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		out = append(out, tag)
		ft := f.Type
		for ft.Kind() == reflect.Slice || ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			out = append(out, schemaKeys(ft)...)
		}
	}
	return out
}

func TestLoadEnvFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secrets.env")
	body := "# comment\n\nTEST_ENVFILE_A=one\nexport TEST_ENVFILE_B=\"two words\"\nTEST_ENVFILE_C='x=y'\nTEST_ENVFILE_SET=file\n"
	tu.Must(t, os.WriteFile(p, []byte(body), 0o600) == nil, "write")
	t.Setenv("TEST_ENVFILE_SET", "shell")
	for _, k := range []string{"TEST_ENVFILE_A", "TEST_ENVFILE_B", "TEST_ENVFILE_C"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	tu.Must(t, LoadEnvFile(p) == nil, "load")
	got := tu.Sprint(os.Getenv("TEST_ENVFILE_A"), os.Getenv("TEST_ENVFILE_B"), os.Getenv("TEST_ENVFILE_C"), os.Getenv("TEST_ENVFILE_SET"))
	tu.Mustf(t, got == "one two words x=y shell", "values: %s", got)
	tu.Must(t, LoadEnvFile(filepath.Join(dir, "missing.env")) == nil, "missing file is fine")
	bad := filepath.Join(dir, "bad.env")
	_ = os.WriteFile(bad, []byte("just words\n"), 0o600)
	tu.Must(t, LoadEnvFile(bad) != nil, "malformed line")
	tu.Must(t, LoadEnvFile(dir) != nil, "unreadable")
	tu.Must(t, unquote(`"`) == `"`, "lone quote kept")
}

func TestSecretsPath(t *testing.T) {
	t.Setenv(EnvSecrets, "/x/s.env")
	tu.Must(t, SecretsPath("/nonexistent") == "/x/s.env", "env override")
	t.Setenv(EnvSecrets, "")
	tu.Must(t, SecretsPath("/nonexistent") == ExpandHome(DefaultEnvFile), "default")
	p := filepath.Join(t.TempDir(), "c.jsonc")
	_ = os.WriteFile(p, []byte(`{"install":{"env_file":"/y/s.env"}}`), 0o600)
	tu.Must(t, SecretsPath(p) == "/y/s.env", "from settings")
	tu.Must(t, Defaults().Install.Label == DefaultLabel, "defaults")
}
