// Command roar routes messages between Rex panes.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/vizkid/rexkit/rex"
	"github.com/vizkid/roar/internal/cli"
	"github.com/vizkid/roar/internal/home"
)

func main() {
	env, err := environment(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "roar:", err)
		os.Exit(2)
	}
	os.Exit(cli.Main(os.Args[1:], env))
}

// Use the account home for Roar and Rex. Other programs, especially
// Antigravity, still need their original profile environment.
func environment(args []string) (cli.Env, error) {
	dir, err := home.Account()
	if err != nil {
		return cli.Env{}, err
	}
	// A profile must never turn a missing account inbox into a successful
	// empty result. Explicit stores and normal first runs can initialize it.
	if len(args) > 0 && args[0] == "inbox" && os.Getenv("ROAR_HOME") == "" && os.Getenv("XDG_STATE_HOME") == "" {
		if profile := os.Getenv("HOME"); profile != "" && filepath.Clean(profile) != dir {
			if _, err := os.Stat(filepath.Join(dir, ".local", "state", "roar", "box")); err != nil {
				return cli.Env{}, fmt.Errorf("cannot open account inbox with a profile HOME: %w; check ROAR_HOME", err)
			}
		}
	}
	rc := rex.Local()
	rc.Env = append(os.Environ(), "HOME="+dir)
	return cli.Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv: func(key string) string {
			if key == "HOME" {
				return dir
			}
			return os.Getenv(key)
		},
		Now: time.Now, Rex: rc,
	}, nil
}
