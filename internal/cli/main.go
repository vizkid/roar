// Package cli implements the roar commands.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vizkid/rexkit/rex"
	"github.com/vizkid/roar/internal/store"
)

// Env is everything a command touches outside its arguments, so tests can
// run commands in-process as if typed in a given pane.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	Now    func() time.Time
	Rex    rex.Client
}

// Exit codes shared by every command.
const (
	exitOK      = 0
	exitWait    = 1 // only `roar ready`: not ready yet
	exitRefused = 2
)

type command func(ctx context.Context, env Env, args []string) error

var commands = map[string]command{
	"send":     cmdSend,
	"inbox":    cmdInbox,
	"read":     cmdRead,
	"status":   cmdStatus,
	"withdraw": cmdWithdraw,
	"resolve":  cmdResolve,
	"ready":    cmdReady,
	"panes":    cmdPanes,
	"deliver":  cmdDeliver,
	"mcp":      cmdMCP,
	"hook":     cmdHook,
	"bind":     cmdBind,
	"enqueue":  cmdEnqueue,
	"setup":    cmdSetup,
	"install":  cmdInstall,
	"daemon":   cmdDaemon,
	"config":   cmdConfig,
}

const usage = `usage: roar <command> [args]

  send <target> [text] [--dry-run]   preview the destination, or store a message and try to deliver it (stdin when no text)
  inbox                      list messages waiting for this pane
  read <id> [--mark]         print a message; --mark marks it read
  status [id...]             show the state of messages you sent
  withdraw <id>              expire your own queued message
  resolve <id> --read|--requeue   settle a message in state unknown
  ready <target>             is the pane's agent at rest with an empty composer? (exit 0 yes, 1 wait, 2 never)
  panes [host] [--all]       list Rex panes: agent, delivery path, readiness, queued messages
  deliver [target...] [--watch]   deliver held messages to panes that are ready
  setup                      add Roar to every Claude, Codex, and Antigravity config root in $HOME
  install [--binary <path>] <host-label>   copy this roar, or another platform's build, to
                             ~/.local/bin on another Rex host, then run setup there
  config [get|set|unset|profile|check] [--host <label>]   show or change timers, limits and backoff
  daemon                     roard: watch held messages and answer other hosts (the service manager runs it)
  enqueue --sha256 <digest>  receive a message from another host (older senders; Roar runs it itself)
  mcp                        the Claude adapter (Claude starts it; do not run it yourself)
  hook codex|agy             the Codex or Antigravity hook (the agent runs it; do not run it yourself)
  bind agy                   in Antigravity: let Roar deliver to this session directly
  bind codex --thread <id> --pid <pid> [--codex-home <dir>]
                             record a daemon-backed Codex thread's pane (a launcher such as Burns runs it)
`

// Main runs one command and returns its exit code.
func Main(args []string, env Env) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(env.Stdout, usage)
		return exitOK
	}
	// A help flag after a command must not reach it as a target or host.
	if len(args) > 1 && (args[1] == "-h" || args[1] == "--help") {
		fmt.Fprint(env.Stdout, usage)
		return exitOK
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(env.Stderr, "roar: unknown_command: %q\n%s", args[0], usage)
		return exitRefused
	}
	if err := applyTimings(env, args[0]); err != nil {
		fmt.Fprintf(env.Stderr, "roar: config: %v\n", err)
		return exitRefused
	}
	resetCommandCache()
	ctx, cancel := commandContext(args[0])
	defer cancel()
	err := cmd(ctx, env, args[1:])
	var silent silentExit
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &silent):
		return int(silent)
	default:
		fmt.Fprintf(env.Stderr, "roar: %v\n", err)
		return exitRefused
	}
}

// commandContext bounds a command at two minutes. A service runs until the
// service manager stops it, and install bounds itself by install.deadline,
// so they get no deadline, only SIGINT and SIGTERM; unlike watchContext,
// the caller can still cancel them.
func commandContext(name string) (context.Context, context.CancelFunc) {
	if name == "daemon" || name == "install" {
		return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	}
	return context.WithTimeout(context.Background(), 2*time.Minute)
}

// watchContext drops the command deadline and ends on SIGINT or SIGTERM.
func watchContext(ctx context.Context) context.Context {
	ctx, _ = signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
	return ctx
}

func openStore(env Env) (*store.Store, error) {
	root := env.Getenv("ROAR_HOME")
	if root == "" {
		var err error
		if root, err = defaultRoot(env); err != nil {
			return nil, err
		}
	}
	st, err := store.Open(root)
	if err != nil {
		return nil, err
	}
	s := timings
	st.Limits = store.Limits{PerRecipient: s.Size("store.unread_per_recipient"), PerHost: s.Size("store.unread_per_host"),
		FilesPerHost: s.Size("store.files_per_host"), Messages: s.Int("store.unread_messages")}
	st.Retention = s.Duration("store.retention")
	return st, nil
}

func defaultRoot(env Env) (string, error) {
	if v := env.Getenv("XDG_STATE_HOME"); v != "" {
		return v + "/roar", nil
	}
	if v := env.Getenv("HOME"); v != "" {
		return v + "/.local/state/roar", nil
	}
	return store.DefaultRoot()
}

// parse handles flags before, between, and after positional arguments.
// Everything after the first "--" is positional. flag.Parse consumes "--"
// without saying so, so the split happens before any parsing.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var tail []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, tail = args[:i], args[i+1:]
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, fmt.Errorf("usage: %v", err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return append(pos, tail...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func usageErr(format string, a ...any) error {
	return fmt.Errorf("usage: "+format, a...)
}

func joinText(words []string) string { return strings.Join(words, " ") }
