package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/vizkid/roar/internal/skill"
)

const (
	agyHookArgs    = " hook agy"
	agyHookTimeout = 10
	agyInitPrompt  = "/roar-bind"
	skillMarker    = "generated-by: roar"
)

// AgyPluginDir is where Roar installs its native Antigravity plugin inside a
// Gemini config root (such as ~/.gemini).
func AgyPluginDir(geminiRoot string) string {
	return filepath.Join(geminiRoot, "config", "plugins", "roar")
}

func agyHookCommand(roar string) string { return quote(roar) + agyHookArgs }

// Agy installs Roar's native Antigravity plugin under geminiRoot/config/plugins/roar.
// It leaves a symlinked plugin or a plugin without Roar's marker untouched.
func Agy(geminiRoot, roar string) (string, error) {
	if strings.IndexFunc(roar, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("roar's path %q has a control character; it cannot go in a hook command", roar)
	}
	dir := AgyPluginDir(geminiRoot)
	if owned, err := agyPluginOwned(dir); err != nil {
		return "", err
	} else if !owned {
		return "plugin left to the operator", nil
	}
	manifest, err := agyManifest()
	if err != nil {
		return "", err
	}
	hooks, err := agyHooks(agyHookCommand(roar))
	if err != nil {
		return "", err
	}
	files := []struct {
		rel  string
		data []byte
	}{
		{"plugin.json", manifest},
		{"hooks.json", hooks},
		{filepath.Join("skills", "roar", "SKILL.md"), []byte(skill.Content)},
		{filepath.Join("skills", "roar-bind", "SKILL.md"), []byte(skill.BindAgyContent)},
	}
	changed := false
	for _, f := range files {
		wrote, err := writeAtomic(filepath.Join(dir, f.rel), f.data)
		if err != nil {
			return "", err
		}
		if wrote {
			changed = true
		}
	}
	if !changed {
		return "ok", nil
	}
	return "plugin written", nil
}

func agyPluginOwned(dir string) (bool, error) {
	for _, p := range []string{dir, filepath.Join(dir, "skills", "roar")} {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return false, nil
		}
	}
	// If the plugin directory already exists, require our skill marker so we
	// never overwrite a plugin the operator wrote by hand.
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	skillPath := filepath.Join(dir, "skills", "roar", "SKILL.md")
	old, err := os.ReadFile(skillPath)
	switch {
	case err == nil:
		return strings.Contains(string(old), skillMarker), nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

func agyManifest() ([]byte, error) {
	m := struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		Version     string `json:"version"`
		Description string `json:"description"`
	}{
		Name:        "roar",
		DisplayName: "Roar",
		Version:     "1.0.0",
		Description: "Native Rex pane messaging for Antigravity CLI",
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func agyHooks(command string) ([]byte, error) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	h := []handler{{Type: "command", Command: command, Timeout: agyHookTimeout}}
	doc := map[string]any{
		"roar": struct {
			SessionStart   []handler `json:"SessionStart"`
			PreInvocation  []handler `json:"PreInvocation"`
			PostInvocation []handler `json:"PostInvocation"`
			Stop           []handler `json:"Stop"`
		}{
			SessionStart:   h,
			PreInvocation:  h,
			PostInvocation: h,
			Stop:           h,
		},
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func writeAtomic(path string, data []byte) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".roar-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), path)
}
