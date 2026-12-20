// Package config reads the JSONC settings file, fills in defaults, checks it
// and resolves each chat into the values the daemon works with. The only
// runtime write to the file is the active profile of a chat.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wjyfelen/sage-chatops/internal/jsonc"
)

// EnvPath names the environment variable that overrides the settings path.
const EnvPath = "SAGE_CHATOPS_CONFIG"

// fromEnv prefixes a value that is read from the environment at load time.
const fromEnv = "env:"

// Config is the whole settings file. config.example.jsonc documents each key.
type Config struct {
	Bots     []Bot       `json:"bots"`
	Chats    []ChatEntry `json:"chats"`
	Claude   Claude      `json:"claude"`
	IM       IM          `json:"im"`
	Limits   Limits      `json:"limits"`
	Approval Approval    `json:"approval"`
	Commands Commands    `json:"commands"`
	Texts    Texts       `json:"texts"`
	Outbound Outbound    `json:"outbound"`
	Alert    Alert       `json:"alert"`
	Log      Log         `json:"log"`
	DataDir  string      `json:"data_dir"`
	Install  Install     `json:"install"`

	// Path is where the file was read from; not part of the file.
	Path string `json:"-"`

	mu sync.Mutex
}

// Bot is one chat bot identity: the member that gets @-mentioned and the
// incoming webhook that posts on the main chat surface.
type Bot struct {
	Name       string `json:"name"`
	MemberID   string `json:"member_id"`
	Webhook    string `json:"webhook"`
	SigningKey string `json:"signing_key"`
}

// ChatEntry is one element of "chats" as written in the file.
type ChatEntry struct {
	Name    string   `json:"name"`
	GroupID string   `json:"group_id"`
	Bot     string   `json:"bot"`
	Askers  []string `json:"askers"`
	// Approvers may run or drop changes Claude proposed in this chat. Empty:
	// only the member whose question led to the proposal. Approvers are also
	// admitted when askers is set, so their approval words reach the bot.
	Approvers []string `json:"approvers"`
	Cwd       string   `json:"cwd"`
	Profile   string   `json:"profile"`
}

// Claude describes how the headless Claude Code process is started.
type Claude struct {
	Exec         string            `json:"exec"`
	Argv         []string          `json:"argv"`
	Env          map[string]string `json:"env"`
	Home         string            `json:"home"`
	Model        string            `json:"model"`
	Cwd          string            `json:"cwd"`
	AddDirs      []string          `json:"add_dirs"`
	MCPFile      string            `json:"mcp_file"`
	ObserveTools []string          `json:"observe_tools"`
	ActTools     []string          `json:"act_tools"`
	ActMode      string            `json:"act_mode"`
	GuideFile    string            `json:"guide_file"`
	HealthPrompt string            `json:"health_prompt"`
	MaxChars     int               `json:"max_chars"`
	Profiles     []Profile         `json:"profiles"`
}

// Profile is a named alternative launch setup a chat can switch to.
type Profile struct {
	Name  string `json:"name"`
	Home  string `json:"home"`
	Exec  string `json:"exec"`
	Model string `json:"model"`
}

// IM selects and configures the chat platform adapter.
type IM struct {
	Adapter     string              `json:"adapter"`
	CLI         string              `json:"cli"`
	Ops         map[string][]string `json:"ops"`
	Events      Events              `json:"events"`
	LockFile    string              `json:"lock_file"`
	ThreadLink  string              `json:"thread_link"`
	Reaction    string              `json:"reaction"`
	KeepFresh   *bool               `json:"keep_token_fresh"`
	RenewAhead  int                 `json:"renew_ahead_sec"`
	RenewCheck  int                 `json:"renew_check_sec"`
	RenewRetry  int                 `json:"renew_retry_sec"`
	StaleAfter  int                 `json:"alert_after_failures"`
	AlertQuiet  int                 `json:"alert_quiet_sec"`
	WebhookWait int                 `json:"webhook_timeout_sec"`
}

// Events configures the long-connection event stream. Polling is always
// kept as a reconciliation fallback: a long connection is not a queue, and
// anything sent while it is down is only recovered by the poll cursor.
type Events struct {
	Enabled      bool `json:"enabled"`
	ReconcileSec int  `json:"reconcile_sec"`
	// ReconcileWindowSec is how far back each fallback poll re-scans. The
	// cursor still covers downtime longer than this window; the window is
	// the safety net for messages the event stream or a single read missed.
	ReconcileWindowSec int `json:"reconcile_window_sec"`
	RetrySec           int `json:"retry_sec"`
}

// Limits holds every timing and sizing knob of the daemon.
type Limits struct {
	PollSec         int   `json:"poll_sec"`
	PollBackoffMax  int   `json:"poll_backoff_max_sec"`
	RescanThreads   int   `json:"rescan_threads"`
	QueueDepth      int   `json:"queue_depth"`
	AnswerTimeout   int   `json:"answer_timeout_sec"`
	ProgressAt      []int `json:"progress_at_sec"`
	ContextMinutes  int   `json:"context_minutes"`
	ContextCap      int   `json:"context_cap"`
	ThreadMemory    int   `json:"thread_memory"`
	DedupMemory     int   `json:"dedup_memory"`
	ThreadRetryGaps []int `json:"thread_retry_gaps_sec"`
	RolloverTurns   int   `json:"rollover_turns"`
	RolloverHours   int   `json:"rollover_hours"`
	RolloverKB      int   `json:"rollover_kb"`
	ApprovalTTL     int   `json:"approval_ttl_sec"`
	ProbeTimeout    int   `json:"probe_timeout_sec"`
	ProbeCache      int   `json:"probe_cache_sec"`
	StartupProbe    int   `json:"startup_probe_sec"`
	HookTimeout     int   `json:"hook_timeout_sec"`
}

// Approval configures the write-operation approval protocol.
type Approval struct {
	Marker  string   `json:"marker"`
	Approve []string `json:"approve"`
	Reject  []string `json:"reject"`
}

// Commands are chat keywords; an empty list or word disables the command.
type Commands struct {
	Abort   []string `json:"abort"`
	Profile string   `json:"profile"`
}

// Outbound configures the optional external content filter.
type Outbound struct {
	Argv    []string `json:"argv"`
	OnError string   `json:"on_error"`
}

// Alert configures the optional external alert hook.
type Alert struct {
	Argv []string `json:"argv"`
}

// Log configures the daemon log file.
type Log struct {
	Level string `json:"level"`
	MaxMB int    `json:"max_mb"`
	Keep  int    `json:"keep"`
}

// Install holds the defaults of `sage-chatops install`; its flags win.
type Install struct {
	Label   string `json:"label"`
	BinDir  string `json:"bin_dir"`
	ShimDir string `json:"shim_dir"`
	EnvFile string `json:"env_file"`
}

// DefaultPath returns the settings location, honouring EnvPath.
func DefaultPath() string {
	if p := os.Getenv(EnvPath); p != "" {
		return p
	}
	return ExpandHome("~/.config/sage-chatops/config.jsonc")
}

// ExpandHome turns a leading "~/" into the user's home directory.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// Load reads, defaults, resolves and validates the file at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.Path = path
	return c, nil
}

// LoadLoose reads the file and applies defaults only: no env lookups and no
// validation. Helpers that just need paths or the IM CLI (installer, CLI
// guard, ids) use it.
func LoadLoose(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := jsonc.Unmarshal(raw, c); err != nil {
		return nil, err
	}
	c.fill()
	c.Path = path
	return c, nil
}

// Parse decodes JSONC, applies defaults, resolves env references and
// validates. Values still holding a "<placeholder>" from the template are
// reported by key path before anything else.
func Parse(raw []byte) (*Config, error) {
	if err := precheck(raw); err != nil {
		return nil, err
	}
	c := &Config{}
	if err := jsonc.Unmarshal(raw, c); err != nil {
		return nil, err
	}
	c.fill()
	if err := c.resolveSecrets(); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// resolveSecrets requires signing keys to be env references and replaces
// every env reference of a bot with the variable's value.
func (c *Config) resolveSecrets() error {
	for i := range c.Bots {
		b := &c.Bots[i]
		if b.SigningKey != "" && !strings.HasPrefix(b.SigningKey, fromEnv) {
			return fmt.Errorf("bots[%d].signing_key: only %q references are accepted", i, fromEnv+"NAME")
		}
		for _, p := range []*string{&b.Webhook, &b.SigningKey} {
			v, err := FromEnv(*p)
			if err != nil {
				return fmt.Errorf("bots[%d]: %w", i, err)
			}
			*p = v
		}
	}
	return nil
}

// FromEnv returns the environment value for "env:NAME" and v otherwise.
func FromEnv(v string) (string, error) {
	name, ok := strings.CutPrefix(v, fromEnv)
	if !ok {
		return v, nil
	}
	val := os.Getenv(name)
	if val == "" {
		return "", fmt.Errorf("environment variable %s is empty or unset", name)
	}
	return val, nil
}

// Validate reports every problem found, joined.
func (c *Config) Validate() error {
	errs := c.checkBots()
	errs = append(errs, c.checkChats()...)
	if c.IM.Events.Enabled && len(c.IM.Ops["event_consume"]) == 0 {
		errs = append(errs, errors.New("im.events.enabled requires a non-empty im.ops.event_consume"))
	}
	if o := c.Outbound.OnError; o != onErrorDeliver && o != onErrorWithhold {
		errs = append(errs, fmt.Errorf("outbound.on_error must be %q or %q", onErrorWithhold, onErrorDeliver))
	}
	errs = append(errs, c.checkTemplates()...)
	return errors.Join(errs...)
}

func (c *Config) checkBots() []error {
	var errs []error
	for i, b := range c.Bots {
		at := fmt.Sprintf("bots[%d]", i)
		// With the event stream enabled a bot may post through lark-cli as
		// the app bot instead of a custom-bot webhook.
		kv := []string{"name", b.Name, "member_id", b.MemberID}
		if !c.IM.Events.Enabled || b.Webhook != "" {
			kv = append(kv, "webhook", b.Webhook)
		}
		errs = append(errs, need(at, kv...)...)
		if c.IM.Events.Enabled && b.Webhook == "" && (len(c.IM.Ops["send_card"]) == 0 || len(c.IM.Ops["send_text"]) == 0) {
			errs = append(errs, fmt.Errorf("%s: webhook is empty, so im.ops.send_card and im.ops.send_text are required", at))
		}
	}
	return errs
}

func (c *Config) checkChats() []error {
	var errs []error
	if len(c.Chats) == 0 {
		errs = append(errs, errors.New("chats: at least one chat is required"))
	}
	bots := map[string]bool{}
	for _, b := range c.Bots {
		bots[b.Name] = true
	}
	profiles := c.profileNames()
	for i, ch := range c.Chats {
		at := fmt.Sprintf("chats[%d]", i)
		errs = append(errs, need(at, "name", ch.Name, "group_id", ch.GroupID, "bot", ch.Bot)...)
		if ch.Bot != "" && !bots[ch.Bot] {
			errs = append(errs, fmt.Errorf("%s: bot %q is not defined in bots", at, ch.Bot))
		}
		if ch.Cwd == "" && c.Claude.Cwd == "" {
			errs = append(errs, fmt.Errorf("%s: cwd is required (here or in claude.cwd)", at))
		}
		errs = append(errs, checkApprovers(at, ch.Approvers)...)
		if ch.Profile != "" && !profiles[ch.Profile] {
			errs = append(errs, fmt.Errorf("%s: profile %q is not defined in claude.profiles", at, ch.Profile))
		}
	}
	return errs
}

// checkApprovers rejects blank member ids: a blank entry would never match a
// sender, so it would silently leave the chat without its intended approver.
func checkApprovers(at string, ids []string) []error {
	var errs []error
	for j, id := range ids {
		if strings.TrimSpace(id) == "" {
			errs = append(errs, fmt.Errorf("%s.approvers[%d]: empty member id", at, j))
		}
	}
	return errs
}

// need reports which of the given (key, value) pairs are empty.
func need(at string, kv ...string) []error {
	var errs []error
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == "" {
			errs = append(errs, fmt.Errorf("%s: %s is required", at, kv[i]))
		}
	}
	return errs
}

func (c *Config) profileNames() map[string]bool {
	out := map[string]bool{}
	for _, p := range c.Claude.Profiles {
		out[p.Name] = true
	}
	return out
}
