package agent

import (
	"context"
	"strings"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/vision"
)

// imageRoute identifies one way to make an image understandable to the main
// model.
type imageRoute int

const (
	imageRouteVisionRole imageRoute = iota
	imageRouteMainNative
	imageRouteSidecar
	imageRouteFast
)

// resolveOutgoingImages converts [image path=...] / memory markers in outgoing
// user messages according to who can actually see, falling through to the next
// candidate when a candidate fails at runtime:
//
//   - an explicitly bound vision role (/setmodel vision) goes first.
//   - main model with (or possibly with) vision: attach real image bytes.
//   - main model known without vision + vision sidecar: cached sidecar
//     description ("borrowed vision").
//   - otherwise a Rabbit/Fast model with verified vision capability.
//   - when none succeed: leave an honest note (never a silent drop).
//
// Markers stay as plain text in the transcript in all cases.
func (a *Agent) resolveOutgoingImages(ctx context.Context, msgs []llm.Message) []llm.Message {
	routes := a.availableImageRoutes()

	out := make([]llm.Message, len(msgs))
	latest := -1
	hasRefs := false
	for i, m := range msgs {
		out[i] = m
		if m.Role == "user" && len(vision.ParseRefs(m.Content)) > 0 {
			latest = i
			hasRefs = true
		}
	}

	if hasRefs && len(routes) > 0 && routes[0] != imageRouteMainNative {
		a.ui.StartWaiting("reading image via " + shortModelName(a.imageRouteModelName(routes[0])) + "…")
		defer a.ui.StopWaiting()
	}

	for i, m := range msgs {
		if m.Role != "user" {
			continue
		}
		refs := vision.ParseRefs(m.Content)
		if len(refs) == 0 {
			continue
		}
		content := m.Content
		var images []string
		for idx, ref := range refs {
			marker := ref.Marker()
			if idx >= vision.MaxImagesPerMessage {
				content = strings.Replace(content, marker, refOmittedNote(), 1)
				continue
			}
			replacement, payload, note := a.resolveOneImage(ctx, routes, i == latest, ref)
			if note != "" {
				replacement = note
			}
			if replacement == "" {
				replacement = a.noVisionNote()
			}
			if payload != "" {
				images = append(images, payload)
			}
			content = strings.Replace(content, marker, replacement, 1)
		}
		out[i].Content = content
		if len(images) > 0 {
			out[i].Images = append(out[i].Images, images...)
		}
	}
	return out
}

func (a *Agent) availableImageRoutes() []imageRoute {
	var routes []imageRoute
	if a.visionRoleMaySee() {
		routes = append(routes, imageRouteVisionRole)
	}
	if a.mainMaySee() {
		routes = append(routes, imageRouteMainNative)
	}
	if a.sidecarMaySee() {
		routes = append(routes, imageRouteSidecar)
	}
	if a.rabbitVisionMaySee() {
		routes = append(routes, imageRouteFast)
	}
	return routes
}

// resolveOneImage tries candidate routes in priority order until one succeeds.
// Local file/memory errors short-circuit immediately (another model cannot read
// a missing file either). Only the newest user message attaches raw pixels.
func (a *Agent) resolveOneImage(ctx context.Context, routes []imageRoute, isLatest bool, ref vision.Ref) (replacement, payload, note string) {
	lastNote := ""
	for _, r := range routes {
		if r == imageRouteMainNative && !isLatest {
			return "(earlier image, no longer attached)", "", ""
		}
		rep, pay, n, localErr := a.tryImageRoute(ctx, r, ref)
		if n == "" {
			return rep, pay, ""
		}
		lastNote = n
		if localErr {
			return "", "", n
		}
	}
	if lastNote != "" {
		return "", "", lastNote
	}
	return "", "", a.noVisionNote()
}

// tryImageRoute runs one candidate. On failure it returns (note, localErr)
// where localErr reports that the image itself is unreadable (do not try other
// models) rather than a model runtime failure (fall through to the next route).
func (a *Agent) tryImageRoute(ctx context.Context, r imageRoute, ref vision.Ref) (replacement, payload, note string, localErr bool) {
	if r == imageRouteMainNative {
		pay, n := a.encodeImageRef(ref)
		if n != "" {
			return "", "", n, true
		}
		if ref.Path != "" {
			a.paths.add(ref.Path)
		}
		return "(image attached)", pay, "", false
	}

	// Description routes: resolve a stable revision key and model-specific
	// cache key first so local file errors short-circuit and rebinding models
	// never serves stale descriptions from a different model.
	var revision string
	var memPayload string
	if ref.ID != "" {
		p, ok := a.imagePayload(ref.ID)
		if !ok {
			return "", "", imageMemoryNote, true
		}
		memPayload = p
		revision = "mem|" + ref.ID
	} else {
		rev, err := vision.CacheKey(ref.Path)
		if err != nil {
			return "", "", "(image unavailable: " + shortVisionError(err) + ")", true
		}
		revision = rev
	}

	model := a.imageRouteModelName(r)
	prefix := "desc"
	wrapOpen, wrapClose := "[sidecar-vision]\n", "\n[/sidecar-vision]"
	routeLabel := "sidecar vision"
	switch r {
	case imageRouteVisionRole:
		prefix = "visionrole"
		wrapOpen, wrapClose = "[vision-role]\n", "\n[/vision-role]"
		routeLabel = "vision role"
	case imageRouteFast:
		prefix = "fast"
		wrapOpen, wrapClose = "[fast-vision]\n", "\n[/fast-vision]"
		routeLabel = "fast vision"
	}
	cacheKey := prefix + "|" + model + "|" + revision
	if cached, ok := a.descCache().Get(cacheKey); ok {
		return wrapOpen + cached + wrapClose, "", "", false
	}

	var (
		desc string
		err  error
	)
	switch r {
	case imageRouteVisionRole:
		a.mu.RLock()
		v := a.visionRole
		a.mu.RUnlock()
		if !v.Enabled() {
			return "", "", "(vision role failed: not configured)", false
		}
		if ref.ID != "" {
			desc, err = v.DescribePayload(ctx, memPayload, "clipboard image", "")
		} else {
			desc, err = v.Describe(ctx, ref.Path, "")
		}
	case imageRouteSidecar:
		a.mu.RLock()
		s := a.side
		a.mu.RUnlock()
		if s == nil || !s.Enabled() {
			return "", "", "(image unavailable: sidecar is not enabled)", false
		}
		if ref.ID != "" {
			desc, err = s.DescribePayload(ctx, memPayload, "clipboard image", "")
		} else {
			desc, err = s.DescribeImage(ctx, ref.Path, "")
		}
	case imageRouteFast:
		c, m := a.rabbitVisionSnapshot()
		if c == nil || m == "" || a.cfg == nil {
			return "", "", "(fast vision failed: model is not configured)", false
		}
		pay := memPayload
		if ref.ID == "" {
			var n string
			pay, n = a.encodeImageRef(ref)
			if n != "" {
				return "", "", n, true
			}
		}
		label := "clipboard image"
		if ref.Path != "" {
			// Keep the prompt free of filesystem paths for the model.
			label = "attached image"
		}
		keepAlive := a.cfg.KeepAliveFor(config.RoleRabbit)
		numCtx := llm.VisionNumCtxFor(m, a.cfg.Model, a.cfg.ContextWindow, 4096, sidecar.DescribeNumPredict)
		desc, err = sidecar.DescribeWithModel(ctx, c, m, keepAlive, numCtx, pay, label, "")
	}
	if err != nil || strings.TrimSpace(desc) == "" {
		msg := "empty description"
		if err != nil {
			msg = shortVisionError(err)
		}
		return "", "", "(" + routeLabel + " failed: " + msg + ")", false
	}
	desc = strings.TrimSpace(desc)
	a.descCache().Put(cacheKey, desc)
	return wrapOpen + desc + wrapClose, "", "", false
}

func (a *Agent) imageRouteModelName(r imageRoute) string {
	switch r {
	case imageRouteVisionRole:
		return a.visionRoleName()
	case imageRouteMainNative:
		if a.cfg != nil {
			return a.cfg.Model
		}
	case imageRouteSidecar:
		if a.cfg != nil {
			return a.cfg.SidecarTargetModel()
		}
	case imageRouteFast:
		_, m := a.rabbitVisionSnapshot()
		return m
	}
	return ""
}

func (a *Agent) noVisionNote() string {
	return "(image unavailable: neither " + a.cfg.Model + " nor the sidecar can see images; switch to a vision-capable model with /setmodel)"
}

func (a *Agent) mainMaySee() bool {
	return a.cfg != nil && (a.cfg.VisionAvailable || !a.cfg.VisionKnown)
}

// visionRoleMaySee reports whether a model is explicitly bound to the vision
// role. Such a binding wins over the main model and the sidecar: the user
// asked for that model to be the eyes.
func (a *Agent) visionRoleMaySee() bool {
	a.mu.RLock()
	v := a.visionRole
	a.mu.RUnlock()
	return v.Enabled()
}

// visionRoleName is the bound vision model name, or "" when unbound.
func (a *Agent) visionRoleName() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.visionRole.Model()
}

// sidecarMaySee reports whether borrowed vision is worth trying: the pool
// is enabled and the sidecar is known-capable (or its capability is
// unknown, in which case the attempt itself is the honest answer).
func (a *Agent) sidecarMaySee() bool {
	if a.cfg == nil {
		return false
	}
	a.mu.RLock()
	side := a.side
	a.mu.RUnlock()
	if side == nil || !side.Enabled() || a.cfg.SidecarUsesMain() {
		return false
	}
	return a.cfg.SidecarVisionAvailable || !a.cfg.SidecarVisionKnown
}

func (a *Agent) descCache() *vision.Cache {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.descCacheStore == nil {
		a.descCacheStore = vision.NewCache()
	}
	return a.descCacheStore
}
