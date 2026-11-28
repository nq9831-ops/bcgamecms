// Package plugin loads and registers game plugin manifests without imposing a
// WASM runtime on the game kernel.
package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"

	"bcgame/internal/game"
)

// Document is the on-disk manifest shape. Config remains opaque to the kernel.
type Document struct {
	game.Manifest
	Config json.RawMessage `json:"config,omitempty"`
}

// Registration is a validated manifest and its opaque plugin configuration.
type Registration struct {
	Manifest game.Manifest
	Config   json.RawMessage
}

// Registry stores one validated registration per game id.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]Registration
	natives map[string]Native
}

// NewRegistry creates an empty plugin registry.
func NewRegistry() *Registry {
	return &Registry{
		entries: make(map[string]Registration),
		natives: make(map[string]Native),
	}
}

// LoadFile reads, decodes, and validates one JSON manifest file.
func LoadFile(path string) (Registration, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Registration{}, fmt.Errorf("plugin: read manifest: %w", err)
	}
	var document Document
	if err := json.Unmarshal(data, &document); err != nil {
		return Registration{}, fmt.Errorf("plugin: decode manifest: %w", err)
	}
	if err := document.Manifest.Validate(); err != nil {
		return Registration{}, err
	}
	if len(document.Config) > 0 && !json.Valid(document.Config) {
		return Registration{}, fmt.Errorf("plugin: invalid config JSON")
	}
	return Registration{Manifest: document.Manifest, Config: document.Config}, nil
}

// Register validates and adds a registration, rejecting duplicate game ids.
func (r *Registry) Register(registration Registration) error {
	if err := registration.Manifest.Validate(); err != nil {
		return err
	}
	if len(registration.Config) > 0 && !json.Valid(registration.Config) {
		return fmt.Errorf("plugin: invalid config JSON")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[string]Registration)
	}
	if _, exists := r.entries[registration.Manifest.GameID]; exists {
		return fmt.Errorf("plugin: game %q is already registered", registration.Manifest.GameID)
	}
	if _, exists := r.natives[registration.Manifest.GameID]; exists {
		return fmt.Errorf("plugin: game %q is already registered as a native", registration.Manifest.GameID)
	}
	r.entries[registration.Manifest.GameID] = cloneRegistration(registration)
	return nil
}

// Get returns the registration for gameID.
func (r *Registry) Get(gameID string) (Registration, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	registration, ok := r.entries[gameID]
	if !ok {
		return Registration{}, false
	}
	return cloneRegistration(registration), true
}

func cloneRegistration(registration Registration) Registration {
	registration.Manifest.Capabilities = append([]string(nil), registration.Manifest.Capabilities...)
	registration.Manifest.Family.Settlement = append([]string(nil), registration.Manifest.Family.Settlement...)
	registration.Config = append(json.RawMessage(nil), registration.Config...)
	return registration
}
