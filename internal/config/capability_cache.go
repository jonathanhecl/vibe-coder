package config

import (
	"net/url"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

const capabilityKeySep = "\x00"

// NormalizeCapabilityScope canonicalizes an endpoint URL into the scope used to
// key per-server capability caches, so two endpoints serving the same model name
// never overwrite each other's capabilities.
func NormalizeCapabilityScope(endpoint string) string {
	raw := strings.TrimSpace(endpoint)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimRight(strings.TrimSpace(endpoint), "/"))
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

// CapabilityCacheKey returns the scoped map key for a model on a given endpoint.
// When scope is empty it falls back to the bare lowercase model name.
func CapabilityCacheKey(scope, model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ""
	}
	s := NormalizeCapabilityScope(scope)
	if s == "" {
		return m
	}
	return s + capabilityKeySep + m
}

// CapabilityCacheModel extracts the bare model name from a capability cache key.
func CapabilityCacheModel(key string) string {
	if idx := strings.Index(key, capabilityKeySep); idx >= 0 {
		return key[idx+len(capabilityKeySep):]
	}
	return key
}

// StoreCapabilityCache records a capability verdict under the model's endpoint
// scope, or under the bare model name when no scope is known. Callers must pass a
// non-nil map.
func StoreCapabilityCache(byModel map[string]bool, scope, model string, value bool) {
	if byModel == nil {
		return
	}
	key := CapabilityCacheKey(scope, model)
	if key == "" {
		return
	}
	byModel[key] = value
}

// LookupCapabilityCache resolves a capability verdict for a model served at
// scope. Scoped entries win; legacy unscoped bare-name entries remain readable.
func LookupCapabilityCache(byModel map[string]bool, scope, model string) (value, known bool) {
	if byModel == nil {
		return false, false
	}
	want := strings.ToLower(strings.TrimSpace(model))
	if want == "" {
		return false, false
	}
	if s := NormalizeCapabilityScope(scope); s != "" {
		if v, ok := lookupScopedModelCapability(byModel, s+capabilityKeySep, want); ok {
			return v, true
		}
	}
	return llm.LookupVision(byModel, want)
}

// lookupScopedModelCapability mirrors llm.LookupVision tag/base matching over
// only the keys carrying the given scope prefix.
func lookupScopedModelCapability(byModel map[string]bool, prefix, want string) (bool, bool) {
	if v, ok := byModel[prefix+want]; ok {
		return v, true
	}
	if v, ok := byModel[prefix+want+":latest"]; ok {
		return v, true
	}
	base, tag := want, ""
	if idx := strings.LastIndex(want, ":"); idx > 0 {
		base, tag = want[:idx], want[idx+1:]
	}
	if tag != "" && tag != "latest" {
		return false, false
	}
	if v, ok := byModel[prefix+base]; ok {
		return v, true
	}
	var match *bool
	for key, v := range byModel {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		modelKey := key[len(prefix):]
		if strings.Contains(modelKey, capabilityKeySep) {
			continue
		}
		keyBase := modelKey
		if idx := strings.LastIndex(modelKey, ":"); idx > 0 {
			keyBase = modelKey[:idx]
		}
		if keyBase != base {
			continue
		}
		if match != nil {
			return false, false
		}
		val := v
		match = &val
	}
	if match != nil {
		return *match, true
	}
	return false, false
}

// RoleEndpointScope returns the normalized endpoint scope serving a role.
func (c *Config) RoleEndpointScope(role Role) string {
	if c == nil {
		return ""
	}
	if role == RoleSidecar && c.SidecarUsesMain() {
		return c.RoleEndpointScope(RoleMain)
	}
	b := c.RoleBinding(role)
	if strings.TrimSpace(b.Provider) != "" {
		if p, ok := c.Provider(b.Provider); ok && strings.TrimSpace(p.Endpoint) != "" {
			return NormalizeCapabilityScope(p.Endpoint)
		}
	}
	switch role {
	case RoleSidecar:
		return NormalizeCapabilityScope(c.rawSidecarEndpoint())
	default:
		return NormalizeCapabilityScope(c.rawModelEndpoint())
	}
}

// CapabilityForRole looks up a cached capability on the endpoint serving role.
func (c *Config) CapabilityForRole(role Role, byModel map[string]bool, model string) (bool, bool) {
	if c == nil {
		return LookupCapabilityCache(byModel, "", model)
	}
	return LookupCapabilityCache(byModel, c.RoleEndpointScope(role), model)
}

// CapabilityForModel resolves the most specific role scope serving model.
func (c *Config) CapabilityForModel(byModel map[string]bool, model string) (bool, bool) {
	if c == nil {
		return LookupCapabilityCache(byModel, "", model)
	}
	return LookupCapabilityCache(byModel, c.scopeForModelName(model), model)
}

func (c *Config) scopeForModelName(model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return c.RoleEndpointScope(RoleMain)
	}
	for _, role := range []Role{RoleMain, RoleSidecar, RoleVision, RoleRabbit} {
		if role == RoleSidecar && strings.TrimSpace(c.SidecarModel) == "" {
			continue
		}
		var name string
		switch role {
		case RoleMain:
			name = c.Model
		case RoleSidecar:
			name = c.SidecarModel
		default:
			name = c.RoleModelName(role)
		}
		if strings.TrimSpace(name) != "" && strings.EqualFold(strings.TrimSpace(name), m) {
			return c.RoleEndpointScope(role)
		}
	}
	return c.RoleEndpointScope(RoleMain)
}

// ModelHasVisionForRole reports whether a model is known to see images on the
// endpoint serving role, falling back to main's flags and the vision binding.
func (c *Config) ModelHasVisionForRole(role Role, modelName string) bool {
	if c == nil {
		return false
	}
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		return false
	}
	if vision, known := c.CapabilityForRole(role, c.VisionByModel, modelName); known && vision {
		return true
	}
	roleModel := strings.TrimSpace(c.RoleModelName(role))
	if role == RoleMain || roleModel == "" {
		roleModel = strings.TrimSpace(c.Model)
	}
	if roleModel == strings.TrimSpace(c.Model) && c.VisionKnown && c.VisionAvailable && strings.EqualFold(roleModel, modelName) {
		return true
	}
	if role == RoleSidecar && roleModel != "" && c.SidecarVisionKnown && c.SidecarVisionAvailable && strings.EqualFold(roleModel, modelName) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(c.RoleModelName(RoleVision)), modelName)
}
