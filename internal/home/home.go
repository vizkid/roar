// Package home resolves the OS account that owns Roar's local data.
package home

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sync"
)

// Account runs at startup, before any goroutines or child processes.
// Without cgo, os/user can synthesize a missing passwd entry from USER
// and HOME. Hide HOME during the first (cached) lookup so that fails
// instead of opening an empty inbox under an agent profile.
var Account = sync.OnceValues(func() (string, error) {
	if dir, ok := os.LookupEnv("HOME"); ok {
		if err := os.Unsetenv("HOME"); err != nil {
			return "", err
		}
		defer os.Setenv("HOME", dir)
	}
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("cannot resolve account home: %w", err)
	}
	if !filepath.IsAbs(u.HomeDir) {
		return "", fmt.Errorf("invalid account home %q", u.HomeDir)
	}
	return u.HomeDir, nil
})
