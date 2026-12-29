package pluginbus

import (
	"fmt"
	"sync"
)

// Registry manages both Track 1 built-in plugins and Track 2 external UDS plugins
// behind a single uniform lookup surface keyed by plugin ID and protocol name.
type Registry struct {
	mu         sync.RWMutex
	byID       map[string]ProviderPlugin
	byProtocol map[string]ProviderPlugin
	order      []string
}

func NewRegistry() *Registry {
	return &Registry{
		byID:       make(map[string]ProviderPlugin),
		byProtocol: make(map[string]ProviderPlugin),
	}
}

// Register validates and binds a ProviderPlugin to its ID and declared protocols.
func (r *Registry) Register(p ProviderPlugin) error {
	if p == nil {
		return fmt.Errorf("cannot register nil plugin")
	}
	m := p.Manifest()
	if m.ID == "" {
		return fmt.Errorf("plugin manifest missing ID")
	}
	if len(m.Protocols) == 0 {
		return fmt.Errorf("plugin %q declares no protocols", m.ID)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byID[m.ID]; exists {
		return fmt.Errorf("duplicate plugin ID: %s", m.ID)
	}
	for _, proto := range m.Protocols {
		if existing, clash := r.byProtocol[proto]; clash && existing != p {
			return fmt.Errorf("protocol %q already claimed by plugin %q", proto, existing.Manifest().ID)
		}
	}
	r.byID[m.ID] = p
	r.order = append(r.order, m.ID)
	for _, proto := range m.Protocols {
		r.byProtocol[proto] = p
	}
	return nil
}

// Unregister detaches a dynamically loaded plugin (used for Track 2 hot-reload).
func (r *Registry) Unregister(pluginID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.byID[pluginID]
	if !ok {
		return
	}
	delete(r.byID, pluginID)
	for proto, owner := range r.byProtocol {
		if owner == p {
			delete(r.byProtocol, proto)
		}
	}
	for i, id := range r.order {
		if id == pluginID {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
}

// ByProtocol resolves the plugin serving protocol.
func (r *Registry) ByProtocol(protocol string) (ProviderPlugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byProtocol[protocol]
	return p, ok
}

// ByID resolves the plugin with the given ID.
func (r *Registry) ByID(id string) (ProviderPlugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byID[id]
	return p, ok
}

// Manifests returns manifests of all registered plugins in registration order.
func (r *Registry) Manifests() []PluginManifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]PluginManifest, 0, len(r.order))
	for _, id := range r.order {
		if p, ok := r.byID[id]; ok {
			out = append(out, p.Manifest())
		}
	}
	return out
}
