package tools

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/visionrole"
)

func TestVisionRouterFallbackChain(t *testing.T) {
	cases := []struct {
		name string

		mainModel   string
		mainKnown   bool
		mainVision  bool
		sideModel   string
		sideKnown   bool
		sideVision  bool
		sidecarOff  bool
		visionRole  bool
		vrFails     bool
		sideFails   bool
		mainFails   bool
		fastModel   string
		fastKnown   bool
		visionByMod map[string]bool

		wantName    string
		wantDesc    string
		wantErrSub  string
		wantMainC   int32
		wantSideC   int32
		wantFastC   int32
		wantVRoleC  int32
		wantMainNum int
	}{
		{
			name:      "vision role failure falls back to sidecar",
			mainModel: "main-text", mainKnown: true, mainVision: false,
			sideModel: "moondream", sideKnown: true, sideVision: true,
			visionRole: true, vrFails: true,
			wantName: "moondream", wantDesc: "side sees",
			wantSideC: 1, wantMainC: 0, wantVRoleC: 1,
		},
		{
			name:      "vision role and sidecar failure fall back to main with main num_ctx",
			mainModel: "main-see", mainKnown: true, mainVision: true,
			sideModel: "moondream", sideKnown: true, sideVision: true,
			visionRole: true, vrFails: true, sideFails: true,
			wantName: "main-see", wantDesc: "main sees",
			wantMainC: 1, wantSideC: 1, wantVRoleC: 1, wantMainNum: 32768,
		},
		{
			name:      "main and sidecar blind falls back to verified fast vision",
			mainModel: "main-text", mainKnown: true, mainVision: false,
			sideModel: "side-text", sideKnown: true, sideVision: false,
			fastModel: "fast-vis", visionByMod: map[string]bool{"fast-vis": true},
			wantName: "fast-vis", wantDesc: "fast sees",
			wantFastC: 1, wantMainC: 0, wantSideC: 0,
		},
		{
			name:      "unverified fast model is never used for vision",
			mainModel: "main-text", mainKnown: true, mainVision: false,
			sideModel: "side-text", sideKnown: true, sideVision: false,
			fastModel: "fast-unverified", visionByMod: map[string]bool{"fast-unverified": false},
			wantErrSub: "neither",
			wantFastC:  0, wantMainC: 0, wantSideC: 0,
		},
		{
			name:      "disabled sidecar skipped even when it has vision",
			mainModel: "main-text", mainKnown: true, mainVision: false,
			sideModel: "moondream", sideKnown: true, sideVision: true, sidecarOff: true,
			fastModel: "fast-vis", visionByMod: map[string]bool{"fast-vis": true},
			wantName: "fast-vis", wantDesc: "fast sees",
			wantFastC: 1, wantSideC: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "photo.png")
			writeDescribeToolImage(t, path)

			cfg := &config.Config{
				Model:                  tc.mainModel,
				ContextWindow:          32768,
				VisionKnown:            tc.mainKnown,
				VisionAvailable:        tc.mainVision,
				SidecarModel:           tc.sideModel,
				SidecarVisionKnown:     tc.sideKnown,
				SidecarVisionAvailable: tc.sideVision,
				SidecarDisabled:        tc.sidecarOff,
				VisionByModel:          tc.visionByMod,
			}
			mainC := &visionFakeClient{reply: "main sees"}
			sideC := &visionFakeClient{reply: "side sees"}
			vrC := &visionFakeClient{reply: "role sees"}
			fastC := &visionFakeClient{reply: "fast sees"}
			if tc.sideFails {
				sideC.err = errors.New("sidecar vision failed")
			}
			if tc.mainFails {
				mainC.err = errors.New("main vision failed")
			}
			if tc.vrFails {
				vrC.err = errors.New("vision role failed")
			}
			if tc.fastModel != "" && !tc.visionByMod[tc.fastModel] && tc.wantName == "fast-vis" {
				fastC.reply = "fast sees"
			}

			pool := sidecar.New(cfg, sideC)
			tool := NewDescribeImageTool(cfg, mainC, pool)
			if tc.visionRole {
				tool.SetVisionRole(visionrole.New(vrC, "role-vis", 0))
			}
			if tc.fastModel != "" {
				tool.SetFastVision(fastC, tc.fastModel)
			}

			name, desc, err := tool.router.ask(context.Background(), visionInput{path: path, label: "photo.png"}, "what is this?")
			if tc.wantErrSub != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) || !strings.Contains(err.Error(), "/setmodel vision") {
					t.Fatalf("expected error containing %q and /setmodel vision, got %v", tc.wantErrSub, err)
				}
			} else {
				if err != nil || name != tc.wantName || desc != tc.wantDesc {
					t.Fatalf("got (%q, %q, %v), want (%q, %q, nil)", name, desc, err, tc.wantName, tc.wantDesc)
				}
			}

			if got := atomic.LoadInt32(&mainC.calls); got != tc.wantMainC {
				t.Fatalf("main calls = %d, want %d", got, tc.wantMainC)
			}
			if got := atomic.LoadInt32(&sideC.calls); got != tc.wantSideC {
				t.Fatalf("sidecar calls = %d, want %d", got, tc.wantSideC)
			}
			if got := atomic.LoadInt32(&fastC.calls); got != tc.wantFastC {
				t.Fatalf("fast calls = %d, want %d", got, tc.wantFastC)
			}
			if got := atomic.LoadInt32(&vrC.calls); got != tc.wantVRoleC {
				t.Fatalf("vision role calls = %d, want %d", got, tc.wantVRoleC)
			}
			if tc.wantMainNum > 0 && mainC.last.Options.NumCtx != tc.wantMainNum {
				t.Fatalf("main vision NumCtx = %d, want %d", mainC.last.Options.NumCtx, tc.wantMainNum)
			}
		})
	}
}
