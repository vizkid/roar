package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/vizkid/roar/internal/setup"
	"github.com/vizkid/roar/internal/store"
)

// cmdSetup adds Roar to every Claude, Codex, and Antigravity config root in $HOME.
func cmdSetup(_ context.Context, env Env, args []string) error {
	if len(args) != 0 {
		return usageErr("roar setup")
	}
	roar, err := os.Executable()
	if err != nil {
		return err
	}
	home := env.Getenv("HOME")
	svcErr := setupService(env, home, roar)
	roots := setup.Find(home, env.Getenv)
	if len(roots.Agy) == 0 && agyInstalled(home) {
		roots.Agy = append(roots.Agy, filepath.Join(home, ".gemini"))
	}
	if len(roots.Claude)+len(roots.Codex)+len(roots.Agy) == 0 {
		fmt.Fprintf(env.Stdout, "no Claude, Codex, or Antigravity config roots in %s\n", home)
		return svcErr
	}
	err = setup.Run(env.Stdout, env.Stderr, home, roar, roots, claudeCLI(home))
	if err == nil {
		err = svcErr
	}
	fmt.Fprint(env.Stdout, `Claude loads the Roar channel only when started with --dangerously-load-development-channels server:roar.
Codex runs the Roar hook only after you trust it: run /hooks once in each Codex home.
Antigravity runs roar commands outside its sandbox only when allowed: add "command(roar bind agy)" and "command(roar send)" to permissions.allow in each Antigravity home's .gemini/antigravity-cli/settings.json.
`)
	if err != nil {
		fmt.Fprintln(env.Stderr, err)
		return silentExit(exitRefused)
	}
	return nil
}

func agyInstalled(home string) bool {
	if _, err := exec.LookPath("agy"); err == nil {
		return true
	}
	_, err := os.Stat(filepath.Join(home, ".local", "bin", "agy"))
	return err == nil
}

// claudeCLI runs the claude binary itself, never a shell function that
// wraps it. A detached Rex block's PATH lacks ~/.local/bin, where the
// native installer puts claude.
func claudeCLI(home string) setup.ClaudeCLI {
	return func(dir string, args ...string) (string, error) {
		bin, err := exec.LookPath("claude")
		if err != nil {
			bin = filepath.Join(home, ".local", "bin", "claude")
			if _, err := os.Stat(bin); err != nil {
				return "", errors.New("claude is not on PATH, so the MCP server was not registered")
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if dir != "" {
			cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+dir)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), fmt.Errorf("claude %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
}

// cmdHook runs the Codex or Antigravity hook. Both always exit 0 so a hook
// never blocks the agent.
func cmdHook(ctx context.Context, env Env, args []string) error {
	if len(args) == 1 && args[0] == "agy" {
		return cmdHookAgy(ctx, env)
	}
	if len(args) != 1 || args[0] != "codex" {
		return usageErr("roar hook codex|agy")
	}
	session, block := env.Getenv("REX_SESSION"), env.Getenv("REX_BLOCK")
	var in struct {
		SessionID string `json:"session_id"`
	}
	if session == "" || block == "" || json.NewDecoder(env.Stdin).Decode(&in) != nil || in.SessionID == "" {
		return nil
	}
	home := codexHome(env)
	rc := localRex(env)
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second) // Codex allows the hook 5 s
	defer cancel()
	// A daemon-backed Codex runs hooks in the daemon, whose REX_BLOCK names
	// the pane that started it. Bind only a pane that really runs this hook.
	p, err := rc.Process(ctx, session, block)
	if err != nil || p.Foreground == nil || !ownPane(ctx, rc, session, block) {
		return nil
	}
	st, err := openStore(env)
	if err != nil {
		return nil
	}
	st.BindCodex(block, store.CodexBinding{Thread: in.SessionID, Session: session, CodexHome: home, PID: p.Foreground.PID, At: env.Now()})
	return nil
}

// setupService installs and restarts roard. ROAR_SERVICE=none skips it, for
// a host with no service manager.
func setupService(env Env, home, roar string) error {
	if env.Getenv("ROAR_SERVICE") == "none" {
		return nil
	}
	if real, err := filepath.EvalSymlinks(roar); err == nil {
		roar = real
	}
	s, err := loadSettings(env, "")
	if err != nil {
		return err
	}
	st, err := openStore(env)
	if err != nil {
		return err
	}
	rexDir := env.Getenv("REX_BIN_DIR")
	if bin, err := exec.LookPath("rex"); rexDir == "" && err == nil {
		rexDir = filepath.Dir(bin)
	}
	spec := setup.ServiceSpec{Home: home, Roar: roar, RexDir: rexDir, GOOS: runtime.GOOS, UID: os.Getuid(),
		RestartDelay: s.Duration("roard.service.restart_delay"), Log: filepath.Join(st.Root(), "roard.err")}
	got, err := setup.Service(spec, func(args ...string) error {
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(env.Stderr, "roard: %v\n", err)
		return err
	}
	fmt.Fprintf(env.Stdout, "roard service: %s (restarted)\n", got)
	return nil
}
