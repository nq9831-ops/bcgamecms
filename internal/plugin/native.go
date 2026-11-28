package plugin

import (
	"fmt"

	"bcgame/internal/game"
)

// Native is an in-process game plugin with a validated capability manifest.
type Native interface {
	ID() string
	Manifest() game.Manifest
	Draw(roundNo string) (resultCode string, meta map[string]string, err error)
}

// RegisterNative validates and adds an in-process plugin, rejecting duplicate ids.
func (r *Registry) RegisterNative(n Native) error {
	if n == nil {
		return fmt.Errorf("plugin: native is required")
	}
	id := n.ID()
	if id == "" {
		return fmt.Errorf("plugin: native id is required")
	}
	manifest := n.Manifest()
	if err := manifest.Validate(); err != nil {
		return err
	}
	if manifest.GameID != id {
		return fmt.Errorf("plugin: native id %q does not match manifest game id %q", id, manifest.GameID)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.natives == nil {
		r.natives = make(map[string]Native)
	}
	if _, exists := r.natives[id]; exists {
		return fmt.Errorf("plugin: native %q is already registered", id)
	}
	if _, exists := r.entries[id]; exists {
		return fmt.Errorf("plugin: game %q is already registered", id)
	}
	r.natives[id] = n
	return nil
}

// GetNative returns the in-process plugin registered for id.
func (r *Registry) GetNative(id string) (Native, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	native, ok := r.natives[id]
	return native, ok
}
