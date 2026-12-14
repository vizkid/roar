package main

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/vizkid/rexkit/rexctl"
	"github.com/vizkid/roar/internal/config"
	"github.com/vizkid/roar/internal/store"
)

func TestProfileHome(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("HOME", profile)
	for _, k := range []string{"ROAR_HOME", "ROAR_CONFIG", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "REX_SERVER", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	env, err := environment(nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := u.HomeDir
	if dir == profile || env.Getenv("HOME") != dir || os.Getenv("HOME") != profile {
		t.Fatalf("account=%q roar=%q profile=%q", dir, env.Getenv("HOME"), os.Getenv("HOME"))
	}
	env.Rex.Bin = "/bin/sh"
	out, err := env.Rex.Run(t.Context(), "-c", `printf %s "$HOME"`)
	if err != nil || string(out) != dir {
		t.Fatalf("Rex HOME=%q: %v", out, err)
	}
	root, err := store.DefaultRoot()
	if err != nil || root != filepath.Join(dir, ".local/state/roar") {
		t.Fatalf("root %q: %v", root, err)
	}
	if got := config.DefaultPath(env.Getenv, env.Getenv("HOME")); got != filepath.Join(dir, ".config/roar/config.toml") {
		t.Fatal(got)
	}
	want := "unix://" + filepath.Join(os.TempDir(), "rex-"+strconv.Itoa(os.Getuid()), "rex/server.sock")
	if runtime.GOOS == "darwin" {
		want = "unix://" + filepath.Join(dir, "Library/Application Support/rex/server.sock")
	}
	if got := rexctl.LocalEndpoint(env.Getenv, env.Getenv("HOME")); got != want {
		t.Fatalf("endpoint %q want %q", got, want)
	}
	t.Setenv("REX_SERVER", "unix:///explicit")
	// The account inbox may not exist on a fresh machine.
	_, statErr := os.Stat(filepath.Join(root, "box"))
	_, err = environment([]string{"inbox"})
	if (err != nil) != (statErr != nil) {
		t.Fatalf("inbox: %v, stat: %v", err, statErr)
	}
	if _, err := os.Stat(filepath.Join(profile, ".local")); !os.IsNotExist(err) {
		t.Fatalf("profile store: %v", err)
	}
	t.Setenv("XDG_STATE_HOME", profile+"/state")
	t.Setenv("XDG_CONFIG_HOME", profile+"/config")
	check := func(state, cfg string) {
		t.Helper()
		e, err := environment([]string{"inbox"})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := store.DefaultRoot(); err != nil || got != state {
			t.Fatalf("root %q: %v", got, err)
		}
		if got := config.DefaultPath(e.Getenv, e.Getenv("HOME")); got != cfg {
			t.Fatal(got)
		}
		if got := rexctl.LocalEndpoint(e.Getenv, e.Getenv("HOME")); got != "unix:///explicit" {
			t.Fatal(got)
		}
	}
	check(profile+"/state/roar", profile+"/config/roar/config.toml")
	t.Setenv("ROAR_HOME", profile+"/explicit")
	t.Setenv("ROAR_CONFIG", profile+"/explicit.toml")
	check(profile+"/explicit", profile+"/explicit.toml")
}
