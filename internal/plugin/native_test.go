package plugin

import (
	"strconv"
	"strings"
	"testing"

	"bcgame/internal/game"
)

type testNative struct {
	id       string
	manifest game.Manifest
}

func (n testNative) ID() string { return n.id }

func (n testNative) Manifest() game.Manifest { return n.manifest }

func (n testNative) Draw(string) (string, map[string]string, error) {
	return "1,2,3", map[string]string{"dice_1": "1", "dice_2": "2", "dice_3": "3"}, nil
}

func validTestManifest(id string) game.Manifest {
	return game.Manifest{
		GameID: id,
		Family: game.Family{
			Lifecycle:     "A1",
			Settlement:    []string{"B1"},
			Participation: "C1",
		},
		Capabilities: []string{"round.lifecycle", "bet.validate"},
	}
}

func TestRegisterNativeAndGetNative(t *testing.T) {
	registry := NewRegistry()
	native := testNative{id: "dice.sicbo", manifest: validTestManifest("dice.sicbo")}
	if err := registry.RegisterNative(native); err != nil {
		t.Fatalf("register native: %v", err)
	}
	got, ok := registry.GetNative(native.ID())
	if !ok || got.ID() != native.ID() {
		t.Fatalf("get native = %T, %v", got, ok)
	}
	if _, ok := registry.GetNative("missing"); ok {
		t.Fatal("missing native must not be found")
	}
}

func TestRegisterNativeRejectsDuplicate(t *testing.T) {
	registry := NewRegistry()
	native := testNative{id: "dice.sicbo", manifest: validTestManifest("dice.sicbo")}
	if err := registry.RegisterNative(native); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if err := registry.RegisterNative(native); err == nil {
		t.Fatal("duplicate native id must be rejected")
	}
}

func TestRegisterNativeRejectsInvalidManifest(t *testing.T) {
	tests := []struct {
		name     string
		manifest game.Manifest
	}{
		{name: "missing game id", manifest: validTestManifest("")},
		{name: "unknown lifecycle", manifest: game.Manifest{GameID: "dice.sicbo", Family: game.Family{Lifecycle: "A9", Settlement: []string{"B1"}, Participation: "C1"}}},
		{name: "missing capabilities", manifest: game.Manifest{GameID: "dice.sicbo", Family: game.Family{Lifecycle: "A2", Settlement: []string{"B1"}, Participation: "C1"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := NewRegistry()
			native := testNative{id: "dice.sicbo", manifest: tt.manifest}
			if err := registry.RegisterNative(native); err == nil {
				t.Fatal("invalid manifest must be rejected")
			}
		})
	}
}

func TestRegisterNativeRejectsIDMismatch(t *testing.T) {
	registry := NewRegistry()
	native := testNative{id: "native.id", manifest: validTestManifest("manifest.id")}
	if err := registry.RegisterNative(native); err == nil {
		t.Fatal("native id must match manifest game id")
	}
}

func TestRegisterNativeConflictsWithRegistration(t *testing.T) {
	registry := NewRegistry()
	manifest := validTestManifest("dice.sicbo")
	if err := registry.Register(Registration{Manifest: manifest}); err != nil {
		t.Fatalf("register manifest: %v", err)
	}
	native := testNative{id: manifest.GameID, manifest: manifest}
	if err := registry.RegisterNative(native); err == nil {
		t.Fatal("native id must not duplicate a registration")
	}
}

func TestRegisterRejectsNativeConflict(t *testing.T) {
	registry := NewRegistry()
	manifest := validTestManifest("dice.sicbo")
	native := testNative{id: manifest.GameID, manifest: manifest}
	if err := registry.RegisterNative(native); err != nil {
		t.Fatalf("register native: %v", err)
	}
	if err := registry.Register(Registration{Manifest: manifest}); err == nil {
		t.Fatal("registration must not duplicate a native id")
	}
}

func TestDiceNativeManifest(t *testing.T) {
	native := NewDiceNative()
	if native.ID() != "dice.sicbo" {
		t.Fatalf("native id = %q, want dice.sicbo", native.ID())
	}
	manifest := native.Manifest()
	if err := manifest.Validate(); err != nil {
		t.Fatalf("invalid dice manifest: %v", err)
	}
	if manifest.Family.Lifecycle != "A1" || manifest.Family.Participation != "C1" ||
		len(manifest.Family.Settlement) != 1 || manifest.Family.Settlement[0] != "B1" {
		t.Fatalf("manifest family = %+v, want A1/B1/C1", manifest.Family)
	}
	if strings.Join(manifest.Capabilities, ",") != "round.lifecycle,bet.validate" {
		t.Fatalf("capabilities = %v", manifest.Capabilities)
	}
}

func TestDiceNativeDrawsValidResults(t *testing.T) {
	native := NewDiceNative()
	for i := 0; i < 1000; i++ {
		resultCode, meta, err := native.Draw(strconv.Itoa(i))
		if err != nil {
			t.Fatalf("draw %d: %v", i, err)
		}
		if err := game.ValidateDiceResult(resultCode); err != nil {
			t.Fatalf("draw %d produced invalid result %q: %v", i, resultCode, err)
		}
		parts := strings.Split(resultCode, ",")
		if len(parts) != 3 || len(meta) != 3 {
			t.Fatalf("draw %d result/meta = %q/%v, want three dice", i, resultCode, meta)
		}
		for j, part := range parts {
			value, err := strconv.Atoi(part)
			if err != nil || value < 1 || value > 6 {
				t.Fatalf("draw %d die %d = %q", i, j+1, part)
			}
			key := "dice_" + strconv.Itoa(j+1)
			if meta[key] != part {
				t.Fatalf("draw %d meta[%s] = %q, want %q", i, key, meta[key], part)
			}
		}
	}
}

func TestRegisterNativeRejectsNil(t *testing.T) {
	registry := NewRegistry()
	if err := registry.RegisterNative(nil); err == nil {
		t.Fatal("nil native must be rejected")
	}
}
