package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vizkid/roar/internal/skill"
)

func TestSetupAgyPlugin(t *testing.T) {
	home := t.TempDir()
	gemini := mkdir(t, home, ".gemini")
	got, err := Agy(gemini, "/bin/roar")
	if err != nil || got != "plugin written" {
		t.Fatalf("first run: %q, %v", got, err)
	}
	dir := AgyPluginDir(gemini)
	if b, err := os.ReadFile(filepath.Join(dir, "skills", "roar", "SKILL.md")); err != nil || string(b) != skill.Content {
		t.Fatalf("roar skill mismatch: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "skills", "roar-bind", "SKILL.md")); err != nil || string(b) != skill.BindAgyContent {
		t.Fatalf("roar-bind skill mismatch: %v", err)
	}
	var manifest struct {
		Name, DisplayName, Version, Description string
	}
	b, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil || json.Unmarshal(b, &manifest) != nil || manifest.Name != "roar" || manifest.Version == "" {
		t.Fatalf("manifest: %s %v", b, err)
	}
	var hooks map[string]map[string][]struct {
		Type, Command string
		Timeout       int
	}
	hb, err := os.ReadFile(filepath.Join(dir, "hooks.json"))
	if err != nil || json.Unmarshal(hb, &hooks) != nil {
		t.Fatalf("hooks: %s %v", hb, err)
	}
	for _, ev := range []string{"SessionStart", "PreInvocation", "PostInvocation", "Stop"} {
		list := hooks["roar"][ev]
		if len(list) != 1 || list[0].Command != "/bin/roar hook agy" || list[0].Timeout != agyHookTimeout {
			t.Fatalf("%s hook = %+v", ev, list)
		}
	}
	if got, err := Agy(gemini, "/bin/roar"); err != nil || got != "ok" {
		t.Fatalf("second run: %q, %v", got, err)
	}
	// A moved binary updates hooks.json in place, with quoting when needed.
	if got, err := Agy(gemini, "/opt/my tools/roar"); err != nil || got != "plugin written" {
		t.Fatalf("moved binary: %q, %v", got, err)
	}
	hb, _ = os.ReadFile(filepath.Join(dir, "hooks.json"))
	hooks = nil
	json.Unmarshal(hb, &hooks)
	if got := hooks["roar"]["PreInvocation"][0].Command; got != "'/opt/my tools/roar' hook agy" {
		t.Fatalf("updated hook command = %q", got)
	}
	// Control characters in binary path are refused.
	if _, err := Agy(t.TempDir(), "/a\nb/roar"); err == nil {
		t.Fatal("accepted control character in agy hook path")
	}
}

func TestSetupAgyLeavesOperatorPluginUntouched(t *testing.T) {
	home := t.TempDir()
	gemini := mkdir(t, home, ".gemini")
	dir := AgyPluginDir(gemini)
	mkdir(t, dir, "skills", "roar")
	custom := "---\nname: roar\ndescription: mine\n---\n"
	if err := os.WriteFile(filepath.Join(dir, "skills", "roar", "SKILL.md"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := Agy(gemini, "/bin/roar"); err != nil || got != "plugin left to the operator" {
		t.Fatalf("unmarked plugin: %q, %v", got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "skills", "roar", "SKILL.md")); string(b) != custom {
		t.Fatal("overwrote operator plugin")
	}

	// Symlinked plugin directory is left alone too.
	home2 := t.TempDir()
	gemini2 := mkdir(t, home2, ".gemini")
	target := mkdir(t, home2, "custom-plugin")
	mkdir(t, gemini2, "config", "plugins")
	if err := os.Symlink(target, AgyPluginDir(gemini2)); err != nil {
		t.Fatal(err)
	}
	if got, err := Agy(gemini2, "/bin/roar"); err != nil || got != "plugin left to the operator" {
		t.Fatalf("symlinked plugin: %q, %v", got, err)
	}
}
