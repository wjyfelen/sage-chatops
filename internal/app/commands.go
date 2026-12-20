package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/bot"
	"github.com/wjyfelen/sage-chatops/internal/config"
	"github.com/wjyfelen/sage-chatops/internal/flock"
	"github.com/wjyfelen/sage-chatops/internal/state"
)

// probe is one doctor check: what was checked, the error, and what to do.
type probe struct {
	what string
	err  error
	fix  string
}

// Doctor runs every check, prints one line per check (with a remedy under
// each failure) and returns 1 when anything failed.
func Doctor(ctx context.Context, cfg *config.Config, w *Wiring, out io.Writer) int {
	_ = os.MkdirAll(cfg.DataDir, 0o700) // health checks run there
	checks := []probe{
		{what: "settings parsed: " + cfg.Path},
		{what: "IM CLI has a signed-in operator", err: signedIn(ctx, w), fix: "sign the IM CLI in again with the operator (user) identity on this host"},
	}
	timeout := secs(cfg.Limits.StartupProbe)
	for _, ch := range cfg.ResolvedChats() {
		tag := " [" + ch.Name + "]"
		checks = append(checks,
			probe{what: "Claude Code answers" + tag + " home=" + homeLabel(ch.Launch.Home),
				err: bot.HealthCheck(ctx, w.Claude, cfg, ch.Launch, timeout), fix: "start claude once with that home and sign in"},
			probe{what: "working directory exists" + tag, err: isDir(ch.Cwd), fix: "set chats[].cwd or claude.cwd to an existing directory"},
		)
		if ch.Webhook != "" {
			checks = append(checks, probe{what: "webhook host reachable" + tag,
				err: dialWebhook(ctx, ch.Webhook, secs(cfg.IM.WebhookWait)),
				fix: "check the bot's webhook value and outbound network access"})
		}
	}
	failed := 0
	fmt.Fprintln(out, "sage-chatops doctor")
	for _, c := range checks {
		if c.err == nil {
			fmt.Fprintf(out, "  ✓ %s\n", c.what)
			continue
		}
		failed++
		fmt.Fprintf(out, "  ✗ %s\n      problem: %v\n      fix:     %s\n", c.what, c.err, c.fix)
	}
	fmt.Fprintf(out, "%d of %d checks failed\n", failed, len(checks))
	if failed > 0 {
		return 1
	}
	return 0
}

func signedIn(ctx context.Context, w *Wiring) error {
	id, err := w.Auth.Identity(ctx)
	if err != nil {
		return err
	}
	if !id.SignedIn {
		return fmt.Errorf("no operator identity (%s)", id.Note)
	}
	return nil
}

func isDir(p string) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New("not a directory")
	}
	return nil
}

// dialWebhook opens a TCP connection to the webhook host; posting a test
// message would be visible to everyone in the chat.
func dialWebhook(ctx context.Context, raw string, timeout time.Duration) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return errors.New("webhook is not a URL")
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return err
	}
	return conn.Close()
}

// Status prints what each chat remembers.
func Status(cfg *config.Config, out io.Writer) int {
	for _, ch := range cfg.ResolvedChats() {
		st, warn, err := state.Open(bot.StatePath(cfg.DataDir, ch.Name), cfg.Limits.DedupMemory, cfg.Limits.ThreadMemory)
		if err != nil {
			fmt.Fprintf(out, "chat %s: state unreadable: %v\n", ch.Name, err)
			continue
		}
		if warn != nil {
			fmt.Fprintf(out, "chat %s: %v\n", ch.Name, warn)
		}
		s := st.Snapshot()
		cursor := "never read"
		if s.CursorMs > 0 {
			cursor = time.UnixMilli(s.CursorMs).Format(time.RFC3339)
		}
		profile := ch.Launch.Profile
		if profile == "" {
			profile = "(claude defaults)"
		}
		fmt.Fprintf(out, "chat %s\n", ch.Name)
		rows := [][2]string{
			{"group", ch.GroupID}, {"profile", profile}, {"read up to", cursor},
			{"main chat", fmt.Sprintf("session %q, %d turns", s.Group.ID, s.Group.Turns)},
			{"threads", fmt.Sprint(len(s.Threads))}, {"approvals", fmt.Sprint(len(s.Asks))},
			{"seen ids", fmt.Sprint(len(s.Processed))},
		}
		for _, r := range rows {
			fmt.Fprintf(out, "  %-11s %s\n", r[0], r[1])
		}
	}
	return 0
}

// Forget drops a chat's conversations and pending approvals; the seen-id
// set and cursor stay, so old messages are not answered again. Stop the
// daemon first, or restart it afterwards.
func Forget(cfg *config.Config, args []string, out, errOut io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(errOut, "usage: sage-chatops forget CHAT")
		return 2
	}
	for _, ch := range cfg.ResolvedChats() {
		if ch.Name != args[0] {
			continue
		}
		st, _, err := state.Open(bot.StatePath(cfg.DataDir, ch.Name), cfg.Limits.DedupMemory, cfg.Limits.ThreadMemory)
		if err == nil {
			st.ResetSessions()
			err = st.Save()
		}
		if err != nil {
			fmt.Fprintln(errOut, err)
			return 1
		}
		fmt.Fprintf(out, "chat %s: conversations and approvals dropped\n", ch.Name)
		return 0
	}
	fmt.Fprintf(errOut, "no chat named %q\n", args[0])
	return 1
}

// Environment of the lark-cli shim.
const (
	envGuardTarget = "SAGE_CHATOPS_GUARD_TARGET"
	envGuardHeld   = "SAGE_CHATOPS_GUARD_HELD"
	envGuardSkip   = "SAGE_CHATOPS_GUARD_SKIP"
	fallbackLock   = "~/.local/state/sage-chatops/im-cli.lock"
)

// Guard runs the real lark-cli while holding the daemon's lock. The optional
// shim installed ahead of lark-cli on PATH calls it, so terminals and other
// agents queue behind the daemon instead of racing it on token refresh.
// target, when not empty, is the real lark-cli (the shim passes it); else it
// comes from $SAGE_CHATOPS_GUARD_TARGET or an absolute im.cli. Each lock and
// unlock is appended to <data_dir>/logs/cli-guard.log.
func Guard(file, target string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	target, lockPath, logPath := guardPaths(file, target)
	if target == "" {
		fmt.Fprintln(stderr, "cli-guard: no real lark-cli known; set "+envGuardTarget+" or an absolute im.cli")
		return 127
	}
	if isSelf(target) {
		fmt.Fprintln(stderr, "cli-guard: "+target+" is this program, not the real lark-cli; reinstall the shim with --real-cli")
		return 127
	}
	cmd := exec.Command(target, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if os.Getenv(envGuardHeld) == "1" || os.Getenv(envGuardSkip) == "1" {
		return exitCode(cmd.Run())
	}
	release, err := flock.New(lockPath).Acquire(context.Background())
	if err != nil {
		fmt.Fprintln(stderr, "cli-guard: lock:", err)
		return 1
	}
	guardLog(logPath, "lock")
	cmd.Env = append(os.Environ(), envGuardHeld+"=1")
	code := exitCode(cmd.Run())
	guardLog(logPath, "unlock")
	release()
	return code
}

// isSelf reports whether path is the running executable, which would make
// the guard call itself forever.
func isSelf(path string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	a, errA := os.Stat(exe)
	b, errB := os.Stat(path)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

func guardPaths(file, target string) (string, string, string) {
	if target == "" {
		target = os.Getenv(envGuardTarget)
	}
	lockPath := config.ExpandHome(fallbackLock)
	logPath := filepath.Join(filepath.Dir(lockPath), "logs", "cli-guard.log")
	if cfg, err := config.LoadLoose(file); err == nil {
		lockPath = cfg.IM.LockFile
		logPath = filepath.Join(cfg.DataDir, "logs", "cli-guard.log")
		if target == "" && filepath.IsAbs(cfg.IM.CLI) {
			target = cfg.IM.CLI
		}
	}
	return target, lockPath, logPath
}

func guardLog(path, event string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s pid=%d %s\n", time.Now().Format(time.RFC3339Nano), os.Getpid(), event)
}

func exitCode(err error) int {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	return 127
}
