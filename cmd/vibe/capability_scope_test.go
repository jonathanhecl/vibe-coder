package main

import (
	"context"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

type scopedProbeClient struct {
	llm.Client
	tags      []llm.Model
	showInfo  llm.Model
	showCalls []string
}

func (c *scopedProbeClient) Tags(context.Context) ([]llm.Model, error) { return c.tags, nil }

func (c *scopedProbeClient) Show(_ context.Context, name string) (llm.Model, error) {
	c.showCalls = append(c.showCalls, name)
	info := c.showInfo
	info.Name = name
	return info, nil
}

func TestResolveVisionSupportNamespacesSameModelAcrossEndpoints(t *testing.T) {
	mainCaps := []string{"completion", "tools"}
	sideCaps := []string{"completion", "tools", "vision"}
	mainFake := &scopedProbeClient{
		tags: []llm.Model{{
			Name: "shared:latest", Capabilities: mainCaps,
			CapabilitiesKnown: true, ThinkingSupportKnown: true, ToolsSupportKnown: true,
		}},
		showInfo: llm.Model{Capabilities: mainCaps, CapabilitiesKnown: true, ContextLength: 8192},
	}
	sideFake := &scopedProbeClient{
		tags: []llm.Model{{
			Name: "shared:latest", Capabilities: sideCaps,
			CapabilitiesKnown: true, ThinkingSupportKnown: true, ToolsSupportKnown: true,
		}},
		showInfo: llm.Model{Capabilities: sideCaps, CapabilitiesKnown: true, ContextLength: 131072},
	}
	cfg := &config.Config{
		Model:           "shared:latest",
		ModelEndpoint:   "http://main.test:11434",
		SidecarModel:    "shared:latest",
		SidecarEndpoint: "http://side.test:11434",
		ContextWindow:   4096,
	}

	resolveVisionSupport(cfg, mainFake, sideFake)

	if !cfg.VisionKnown || cfg.VisionAvailable {
		t.Fatalf("main endpoint reports text-only model: got VisionKnown=%t VisionAvailable=%t", cfg.VisionKnown, cfg.VisionAvailable)
	}
	if !cfg.SidecarVisionKnown || !cfg.SidecarVisionAvailable {
		t.Fatalf("sidecar endpoint reports vision model: got SidecarVisionKnown=%t SidecarVisionAvailable=%t", cfg.SidecarVisionKnown, cfg.SidecarVisionAvailable)
	}
	// Sidecar Show must never run (Tags already known and contextModel is main only),
	// and sidecar's 131072 context window must never raise main's context window.
	if len(sideFake.showCalls) != 0 {
		t.Fatalf("unexpected sidecar Show probes: %v", sideFake.showCalls)
	}
	if cfg.ContextWindow != 8192 {
		t.Fatalf("main context window should be 8192 from main endpoint only, got %d", cfg.ContextWindow)
	}
}
