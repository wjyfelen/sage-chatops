package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	chatopsbot "github.com/wjyfelen/claude-chatops-bot"
	"github.com/wjyfelen/claude-chatops-bot/internal/config"
	"github.com/wjyfelen/claude-chatops-bot/internal/im"
	"github.com/wjyfelen/claude-chatops-bot/internal/install"
	"github.com/wjyfelen/claude-chatops-bot/internal/logx"
)

// Start is the program entry point. Started under the name lark-cli (the
// shim link written by `install --shim`) it acts as cli-guard; otherwise it
// runs the command line.
func Start(argv0 string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if filepath.Base(argv0) == install.ShimName {
		return ShimMain(args, stdin, stdout, stderr)
	}
	return Main(args, stdout, stderr)
}

// ShimMain runs the real lark-cli recorded at install time under the lock.
func ShimMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	var si install.ShimInfo
	if err == nil {
		si, err = install.ReadShimInfo(exe)
	}
	if err != nil {
		fmt.Fprintln(stderr, "lark-cli shim:", err, "(run `chatops-bot install --shim` again)")
		return 127
	}
	return Guard(si.Config, si.Target, args, stdin, stdout, stderr)
}

// hostFor is replaced in tests so no service manager is ever called.
var hostFor = func(out io.Writer) (install.Host, error) {
	return install.CurrentHost(runtime.GOOS, out, chatopsbot.ExampleConfig)
}

// Setup runs `install` or `uninstall` with their flags.
func Setup(cmd, file string, args []string, stdout, stderr io.Writer) int {
	o := install.Options{Settings: file}
	fl := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.StringVar(&o.Label, "name", "", "service name (default: install.label)")
	fl.StringVar(&o.BinDir, "bin", "", "binary directory (default: install.bin_dir)")
	fl.StringVar(&o.ShimDir, "shim-dir", "", "directory of the lark-cli shim; must lead PATH (default: install.shim_dir)")
	fl.BoolVar(&o.DryRun, "dry-run", false, "print the plan without changing anything")
	if cmd == "install" {
		fl.StringVar(&o.EnvFile, "secrets", "", "KEY=VALUE file behind env: values (default: install.env_file)")
		fl.StringVar(&o.DataDir, "data", "", "state and logs (default: data_dir)")
		fl.BoolVar(&o.Shim, "shim", false, "also put a lark-cli shim in front of the real lark-cli")
		fl.StringVar(&o.RealCLI, "real-cli", "", "path of the real lark-cli (default: first one on PATH outside the shim directory)")
		fl.BoolVar(&o.NoServ, "no-service", false, "install files only; do not register or start the service")
	}
	if err := fl.Parse(args); err != nil || fl.NArg() > 0 {
		return 2
	}
	h, err := hostFor(stdout)
	if err == nil {
		if cmd == "install" {
			err = install.Install(o, h)
		} else {
			err = install.Uninstall(o, h)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
		return 1
	}
	return 0
}

// idsMax is the largest page the default read_before operation can request.
const idsMax = 50

// IDs prints the latest messages of a group with their sender and mention
// ids, the values bots[].member_id and chats[].askers need. It reads the
// settings without validating them, so it works before they are filled in.
func IDs(file string, args []string, stdout, stderr io.Writer) int {
	n := 20
	if len(args) == 2 {
		v, err := strconv.Atoi(args[1])
		if err != nil || v < 1 || v > idsMax {
			args = nil
		}
		n = v
	}
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintf(stderr, "usage: chatops-bot ids GROUP_ID [COUNT 1-%d]\n", idsMax)
		return 2
	}
	cfg, err := config.LoadLoose(file)
	if err != nil {
		cfg = config.Defaults()
	}
	w, err := Wire(cfg, logx.Discard())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return listIDs(context.Background(), w.Deps.Reader, args[0], n, stdout, stderr)
}

func listIDs(ctx context.Context, r im.Reader, group string, n int, stdout, stderr io.Writer) int {
	msgs, err := r.Earlier(ctx, group, time.Now().UnixMilli(), n)
	if err != nil {
		fmt.Fprintln(stderr, "ids:", err)
		return 1
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].CreateMs < msgs[j].CreateMs })
	fmt.Fprintf(stdout, "%d messages in %s, oldest first\n", len(msgs), group)
	for _, m := range msgs {
		bot := ""
		if m.SenderIsBot {
			bot = "  [bot]"
		}
		fmt.Fprintf(stdout, "\n%s  sender %s%s%s\n", stamp(m.CreateMs), m.SenderID, named(m.SenderName), bot)
		fmt.Fprintf(stdout, "  text  %s\n", snippet(m.Text))
		for _, x := range m.Mentions {
			fmt.Fprintf(stdout, "  @     %s%s\n", x.ID, named(x.Name))
		}
	}
	fmt.Fprintln(stdout, "\nbots[].member_id: the @ id shown next to your bot in a message that mentions it.")
	fmt.Fprintln(stdout, "chats[].askers:   sender ids of the people allowed to ask (optional).")
	return 0
}

func stamp(ms int64) string {
	if ms == 0 {
		return "(no time)"
	}
	return time.UnixMilli(ms).Format("2006-01-02 15:04")
}

func named(name string) string {
	if name == "" {
		return ""
	}
	return " (" + name + ")"
}

func snippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return s
}
