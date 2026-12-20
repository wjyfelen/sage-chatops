// Package app builds the real dependencies and implements the command line
// (run, doctor, status, forget, ids, install, uninstall, cli-guard, version).
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/bot"
	"github.com/wjyfelen/sage-chatops/internal/config"
	"github.com/wjyfelen/sage-chatops/internal/execx"
	"github.com/wjyfelen/sage-chatops/internal/filter"
	"github.com/wjyfelen/sage-chatops/internal/flock"
	"github.com/wjyfelen/sage-chatops/internal/im"
	"github.com/wjyfelen/sage-chatops/internal/im/feishu"
	"github.com/wjyfelen/sage-chatops/internal/logx"
	"github.com/wjyfelen/sage-chatops/internal/runner"
	"github.com/wjyfelen/sage-chatops/internal/tmpl"
)

// Version is set at build time: -ldflags "-X .../internal/app.Version=v1.2.3".
var Version = "dev"

// ExitStartup is returned when Claude Code is not usable at start-up
// (EX_TEMPFAIL from sysexits.h: the service manager should retry later).
const ExitStartup = 75

const help = `sage-chatops answers @-mentions in team chats with a local Claude Code.

Usage:
  sage-chatops [-config FILE] COMMAND [ARGS]

Commands:
  run              serve every configured chat (the default)
  doctor           check settings, IM sign-in, Claude Code and webhooks
  status           show what each chat remembers
  forget CHAT      drop CHAT's conversations and pending approvals
  ids GROUP [N]    list the last N messages of a group with sender and mention ids
  install [FLAGS]  install the binary, settings, secrets file and user service
                   (-h lists the flags; --dry-run shows the plan only)
  uninstall        remove the service, the binary and the lark-cli shim
  cli-guard ARGS   run the real lark-cli while holding the shared lock
  version          print the build version

run, doctor, status, forget and ids first load the secrets file
(install.env_file, or $SAGE_CHATOPS_ENV_FILE) when it exists.
`

// Main runs the command line and returns the exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sage-chatops", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("config", config.DefaultPath(), "settings file (or $"+config.EnvPath+")")
	fs.Usage = func() { fmt.Fprint(stderr, help) }
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cmd, rest := "run", fs.Args()
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	}
	switch cmd {
	case "version":
		fmt.Fprintln(stdout, Version)
		return 0
	case "cli-guard":
		return Guard(*file, "", rest, os.Stdin, stdout, stderr)
	case "install", "uninstall":
		return Setup(cmd, *file, rest, stdout, stderr)
	}
	return withSettings(*file, cmd, rest, stdout, stderr)
}

// withSettings loads the secrets file, then the settings, and runs a command
// that needs them.
func withSettings(file, cmd string, rest []string, stdout, stderr io.Writer) int {
	if err := config.LoadEnvFile(config.SecretsPath(file)); err != nil {
		fmt.Fprintln(stderr, "secrets:", err)
		return 1
	}
	if cmd == "ids" {
		return IDs(file, rest, stdout, stderr)
	}
	cfg, err := config.Load(file)
	if err != nil {
		fmt.Fprintln(stderr, "settings:", err)
		if errors.Is(err, config.ErrEmpty) || errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "hint: copy config.example.jsonc to %s and fill it in, or run `sage-chatops install`\n", file)
		}
		return 1
	}
	return dispatch(cfg, cmd, rest, stdout, stderr)
}

func dispatch(cfg *config.Config, cmd string, rest []string, stdout, stderr io.Writer) int {
	switch cmd {
	case "run":
		return daemon(cfg, stderr)
	case "doctor":
		w, err := Wire(cfg, logx.Discard())
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return Doctor(context.Background(), cfg, w, stdout)
	case "status":
		return Status(cfg, stdout)
	case "forget":
		return Forget(cfg, rest, stdout, stderr)
	}
	fmt.Fprint(stderr, help)
	return 2
}

// Wiring is the set of real collaborators built from the settings.
type Wiring struct {
	Auth       im.Auth
	Background func(ctx context.Context) // adapter housekeeping (token renewal)
	Claude     *runner.Runner
	Deps       bot.Deps
}

// outputCap bounds the captured output of any subprocess.
const outputCap = 64 << 20

type adapter struct {
	reader     im.Reader
	actor      im.Actor
	auth       im.Auth
	events     im.EventSource
	background func(ctx context.Context)
	broadcast  func(ch config.Chat) im.Broadcaster
}

// adapters maps im.adapter to its constructor.
var adapters = map[string]func(cfg *config.Config, cmd execx.OS, log *slog.Logger) adapter{
	"feishu": feishuAdapter,
}

func feishuAdapter(cfg *config.Config, cmd execx.OS, log *slog.Logger) adapter {
	cli := &feishu.CLI{Bin: cfg.IM.CLI, Cmd: cmd, Lock: flock.New(cfg.IM.LockFile), Env: []string{feishu.GuardHeldEnv}}
	client := &feishu.Client{CLI: cli, Ops: cfg.IM.Ops}
	a := adapter{reader: client, actor: client, auth: client,
		broadcast: func(ch config.Chat) im.Broadcaster {
			if ch.Webhook == "" {
				return &feishu.BotChat{Client: client, ChatID: ch.GroupID}
			}
			return &feishu.Webhook{URL: ch.Webhook, Secret: ch.SigningKey, Timeout: secs(cfg.IM.WebhookWait)}
		}}
	if cfg.IM.Events.Enabled {
		a.events = &feishu.EventSource{
			Bin: cfg.IM.CLI, Args: tmpl.Expand(cfg.IM.Ops["event_consume"], tmpl.Vars{}),
			Cmd: cmd, Env: []string{feishu.GuardSkipEnv}, Log: log,
			Retry: secs(cfg.IM.Events.RetrySec), RetryMax: secs(cfg.Limits.PollBackoffMax),
		}
	}
	if *cfg.IM.KeepFresh {
		f := &feishu.Freshener{Auth: client, Renewer: client, Ahead: secs(cfg.IM.RenewAhead),
			Check: secs(cfg.IM.RenewCheck), Retry: secs(cfg.IM.RenewRetry), Log: log}
		a.background = f.Run
	}
	return a
}

// Wire builds the real dependencies for the configured adapter.
func Wire(cfg *config.Config, log *slog.Logger) (*Wiring, error) {
	mk, ok := adapters[cfg.IM.Adapter]
	if !ok {
		return nil, fmt.Errorf("im.adapter %q is not supported", cfg.IM.Adapter)
	}
	osCmd := execx.OS{MaxOutput: outputCap}
	a := mk(cfg, osCmd, log)
	claude := &runner.Runner{Bin: cfg.Claude.Exec, Args: cfg.Claude.Argv, Env: cfg.Claude.Env, Cmd: osCmd, MaxOutputRunes: cfg.Claude.MaxChars}
	w := &Wiring{Auth: a.auth, Background: a.background, Claude: claude}
	w.Deps = bot.Deps{
		Cfg: cfg, Reader: a.reader, Actor: a.actor, Auth: a.auth, Claude: claude, Log: log,
		Events:      a.events,
		Broadcaster: a.broadcast, Filter: outboundFilter(cfg, osCmd, log), Alert: alertHook(cfg, osCmd, log),
	}
	return w, nil
}

func secs(n int) time.Duration { return time.Duration(n) * time.Second }

func outboundFilter(cfg *config.Config, cmd execx.Commander, log *slog.Logger) filter.Filter {
	if len(cfg.Outbound.Argv) == 0 {
		return filter.Passthrough{}
	}
	inner := &filter.Exec{Argv: cfg.Outbound.Argv, Cmd: cmd, Timeout: secs(cfg.Limits.HookTimeout)}
	return &filter.Guarded{Inner: inner, OnError: cfg.Outbound.OnError, Log: log}
}

// alertHook runs alert.argv ({chat} {title} {body}); nil when unset.
func alertHook(cfg *config.Config, cmd execx.Commander, log *slog.Logger) func(context.Context, string, string, string) {
	if len(cfg.Alert.Argv) == 0 {
		return nil
	}
	return func(ctx context.Context, chat, title, body string) {
		argv := tmpl.Expand(cfg.Alert.Argv, tmpl.Vars{Scalars: map[string]string{"chat": chat, "title": title, "body": body}})
		if len(argv) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, secs(cfg.Limits.HookTimeout))
		defer cancel()
		res, err := cmd.Run(ctx, execx.Spec{Name: argv[0], Args: argv[1:]})
		if err != nil || res.ExitCode != 0 {
			log.Error("alert hook failed", "exit", res.ExitCode, "err", err, "stderr", string(res.Stderr))
		}
	}
}

func daemon(cfg *config.Config, stderr io.Writer) int {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_ = os.Chmod(cfg.DataDir, 0o700)
	lf, err := logx.OpenRotating(filepath.Join(cfg.DataDir, "logs", "daemon.log"), int64(cfg.Log.MaxMB)<<20, cfg.Log.Keep)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer lf.Close()
	log := logx.New(lf, cfg.Log.Level)
	w, err := Wire(cfg, log)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return Serve(ctx, cfg, w, log)
}

// Serve health-checks Claude Code for every chat, then runs until ctx is
// done. A failed check is reported on the affected chats and the process
// exits with ExitStartup so the service manager retries with its delay.
func Serve(ctx context.Context, cfg *config.Config, w *Wiring, log *slog.Logger) int {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Error("data dir", "err", err)
		return 1
	}
	if err := startupCheck(ctx, cfg, w); err != nil {
		log.Error("claude code is not usable; exiting", "err", err)
		return ExitStartup
	}
	b, err := bot.New(w.Deps)
	if err != nil {
		log.Error("start failed", "err", err)
		return 1
	}
	if w.Background != nil {
		go w.Background(ctx)
	}
	log.Info("serving", "chats", len(b.Workers()), "version", Version)
	b.Run(ctx)
	log.Info("stopped")
	return 0
}

func startupCheck(ctx context.Context, cfg *config.Config, w *Wiring) error {
	tried := map[config.Launch]error{}
	var all error
	t := cfg.Texts
	for _, ch := range cfg.ResolvedChats() {
		err, seen := tried[ch.Launch]
		if !seen {
			err = bot.HealthCheck(ctx, w.Claude, cfg, ch.Launch, secs(cfg.Limits.StartupProbe))
			tried[ch.Launch] = err
		}
		if err == nil {
			continue
		}
		all = errors.Join(all, fmt.Errorf("%s: %w", ch.Name, err))
		body := config.Fill(t.StartupBody, "home", homeLabel(ch.Launch.Home), "reason", err.Error())
		card := im.Card{Title: t.StartupTitle, Tag: t.TagFailed, Tone: im.ToneFailure, Body: body}
		_ = w.Deps.Broadcaster(ch).PostCard(ctx, card)
		if w.Deps.Alert != nil {
			w.Deps.Alert(ctx, ch.Name, t.StartupTitle, body)
		}
	}
	return all
}

func homeLabel(h string) string {
	if h == "" {
		return "(default)"
	}
	return h
}
