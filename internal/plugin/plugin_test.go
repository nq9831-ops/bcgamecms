package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func writeManifest(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return path
}

func TestLoadFileValidatesAndPreservesConfig(t *testing.T) {
	path := writeManifest(t, `{
		"game_id": "dice.sicbo",
		"family": {"lifecycle": "A1", "settlement": ["B1"], "participation": "C1"},
		"capabilities": ["round.lifecycle", "bet.validate"],
		"config": {"min_stake_minor": 100}
	}`)
	registration, err := LoadFile(path)
	if err != nil {
		t.Fatalf("load valid manifest: %v", err)
	}
	if registration.Manifest.GameID != "dice.sicbo" {
		t.Fatalf("game id = %q, want dice.sicbo", registration.Manifest.GameID)
	}
	if string(registration.Config) != `{"min_stake_minor": 100}` {
		t.Fatalf("config = %s, want preserved JSON", registration.Config)
	}

	registry := NewRegistry()
	if err := registry.Register(registration); err != nil {
		t.Fatalf("register: %v", err)
	}
	got, ok := registry.Get("dice.sicbo")
	if !ok || got.Manifest.Family.Lifecycle != "A1" {
		t.Fatalf("registry get = %+v, %v", got, ok)
	}
	if err := registry.Register(registration); err == nil {
		t.Fatal("duplicate game id must be rejected")
	}
}

func TestLoadFileRejectsInvalidManifest(t *testing.T) {
	path := writeManifest(t, `{
		"game_id": "dice.sicbo",
		"family": {"lifecycle": "A2", "settlement": ["B1"], "participation": "C1"},
		"capabilities": ["round.lifecycle"]
	}`)
	if _, err := LoadFile(path); err == nil {
		t.Fatal("manifest missing A2 capabilities must be rejected")
	}
}

func TestLoadFileRejectsMalformedJSON(t *testing.T) {
	path := writeManifest(t, `{"game_id":`)
	if _, err := LoadFile(path); err == nil {
		t.Fatal("malformed JSON must be rejected")
	}
}
