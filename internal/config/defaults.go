package config

// Defaults. Only generic executable names and neutral numbers have a
// default; anything tied to a deployment (ids, webhooks, directories, model
// names, chat keywords) is empty until the operator sets it. README.md
// ("Defaults and why") explains each number.
const (
	DefaultClaudeExec   = "claude"
	DefaultCLI          = "lark-cli"
	DefaultAdapter      = "feishu"
	DefaultActMode      = "acceptEdits"
	DefaultDataDir      = "~/.local/state/sage-chatops"
	DefaultMarker       = "[[needs-approval]]"
	DefaultHealthPrompt = "Answer with the word ready and nothing else."
	DefaultReaction     = "Typing"
	DefaultLogLevel     = "info"
	DefaultLabel        = "sage-chatops"
	DefaultBinDir       = "~/.local/bin"
	DefaultEnvFile      = "~/.config/sage-chatops/secrets.env"

	onErrorWithhold = "withhold"
	onErrorDeliver  = "deliver"
)

// DefaultObserveTools are the read-class tools allowed before approval.
var DefaultObserveTools = []string{"Read", "Grep", "Glob"}

// Default list-valued limits.
var (
	DefaultProgressAt      = []int{90, 300, 720}
	DefaultThreadRetryGaps = []int{5, 20, 60, 180}
)

type intField struct {
	p *int
	v int
}

func (c *Config) intFields() []intField {
	l, im := &c.Limits, &c.IM
	return []intField{
		{&l.PollSec, 8}, {&l.PollBackoffMax, 240}, {&l.RescanThreads, 5}, {&l.QueueDepth, 32},
		{&l.AnswerTimeout, 900}, {&l.ContextMinutes, 20}, {&l.ContextCap, 12},
		{&l.ThreadMemory, 32}, {&l.DedupMemory, 4096}, {&l.RolloverTurns, 30},
		{&l.RolloverHours, 12}, {&l.RolloverKB, 768}, {&l.ApprovalTTL, 900},
		{&l.ProbeTimeout, 45}, {&l.ProbeCache, 600}, {&l.StartupProbe, 60}, {&l.HookTimeout, 20},
		{&im.RenewAhead, 300}, {&im.RenewCheck, 900}, {&im.RenewRetry, 30},
		{&im.StaleAfter, 3}, {&im.AlertQuiet, 3600}, {&im.WebhookWait, 10},
		{&im.Events.ReconcileSec, 300}, {&im.Events.ReconcileWindowSec, 1800}, {&im.Events.RetrySec, 5},
		{&c.Claude.MaxChars, 40000}, {&c.Log.MaxMB, 20}, {&c.Log.Keep, 3},
	}
}

type strField struct {
	p *string
	v string
}

func (c *Config) strFields() []strField {
	return []strField{
		{&c.Claude.Exec, DefaultClaudeExec}, {&c.Claude.ActMode, DefaultActMode},
		{&c.Claude.HealthPrompt, DefaultHealthPrompt}, {&c.IM.CLI, DefaultCLI},
		{&c.IM.Adapter, DefaultAdapter}, {&c.IM.Reaction, DefaultReaction},
		{&c.Approval.Marker, DefaultMarker}, {&c.Outbound.OnError, onErrorWithhold},
		{&c.Log.Level, DefaultLogLevel}, {&c.DataDir, DefaultDataDir},
		{&c.Install.Label, DefaultLabel}, {&c.Install.BinDir, DefaultBinDir},
		{&c.Install.ShimDir, DefaultBinDir}, {&c.Install.EnvFile, DefaultEnvFile},
	}
}

// fill applies every default and expands "~/" in path-valued keys.
func (c *Config) fill() {
	for _, f := range c.intFields() {
		if *f.p <= 0 {
			*f.p = f.v
		}
	}
	for _, f := range c.strFields() {
		if *f.p == "" {
			*f.p = f.v
		}
	}
	c.fillLists()
	c.Texts.fill()
	c.fillTemplates()
	c.DataDir = ExpandHome(c.DataDir)
	if c.IM.LockFile == "" {
		c.IM.LockFile = c.DataDir + "/im-cli.lock"
	}
	c.IM.LockFile = ExpandHome(c.IM.LockFile)
	c.Claude.Home = ExpandHome(c.Claude.Home)
	c.Claude.Cwd = ExpandHome(c.Claude.Cwd)
	for i := range c.Claude.AddDirs {
		c.Claude.AddDirs[i] = ExpandHome(c.Claude.AddDirs[i])
	}
}

func (c *Config) fillLists() {
	if len(c.Claude.ObserveTools) == 0 {
		c.Claude.ObserveTools = append([]string(nil), DefaultObserveTools...)
	}
	if len(c.Limits.ProgressAt) == 0 {
		c.Limits.ProgressAt = append([]int(nil), DefaultProgressAt...)
	}
	if len(c.Limits.ThreadRetryGaps) == 0 {
		c.Limits.ThreadRetryGaps = append([]int(nil), DefaultThreadRetryGaps...)
	}
	if c.IM.KeepFresh == nil {
		on := true
		c.IM.KeepFresh = &on
	}
}

// Defaults returns settings holding only the defaults, for helpers that run
// before a settings file exists.
func Defaults() *Config {
	c := &Config{}
	c.fill()
	return c
}
