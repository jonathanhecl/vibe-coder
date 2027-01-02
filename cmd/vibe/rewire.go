package main

import (
	"github.com/jonathanhecl/vibe-coder/internal/agent"
	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/decision"
	"github.com/jonathanhecl/vibe-coder/internal/permissions"
	"github.com/jonathanhecl/vibe-coder/internal/session"
	"github.com/jonathanhecl/vibe-coder/internal/sidecar"
	"github.com/jonathanhecl/vibe-coder/internal/slash"
	"github.com/jonathanhecl/vibe-coder/internal/swarm"
	"github.com/jonathanhecl/vibe-coder/internal/tools"
)

func mainTargetKey(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.RoleBinding(config.RoleMain).Provider + "|" + cfg.EffectiveModelEndpoint() + "|" + cfg.Model
}

// makeProviderRewirer returns a callback that rebuilds and hot-swaps every
// runtime LLM client and role consumer when providers or role bindings change
// during an interactive session.
func makeProviderRewirer(
	cfg *config.Config,
	ag *agent.Agent,
	sess *session.Session,
	perm *permissions.Manager,
	reg *tools.Registry,
	uiBox *uiHolder,
	slashCtx *slash.Ctx,
	swarmMgr ...*swarm.Manager,
) func() {
	var sw *swarm.Manager
	if len(swarmMgr) > 0 {
		sw = swarmMgr[0]
	}
	lastMainKey := mainTargetKey(cfg)
	return func() {
		if cfg == nil {
			return
		}
		mainClient := createLLMClient(cfg.EffectiveModelEndpoint(), cfg.ModelApiKey, cfg.IsModelOpenAI())
		sideClient := sidecarClientFor(cfg, mainClient)
		visionRole := newVisionRole(cfg, mainClient, sideClient)
		fastClient, fastModel := fastRetrievalFor(cfg, mainClient, sideClient)
		embedClient := embeddingClientFor(cfg, mainClient, sideClient)

		var decider decision.Decider
		if dc := decision.FromConfig(cfg); dc != nil {
			decider = dc
		}

		// Role bindings may have changed capabilities: fill gaps for vision and
		// rabbit models before resolving fast-vision candidates.
		probeRoleVisionModels(cfg, mainClient, sideClient)
		fastVClient, fastVModel := fastVisionFor(cfg, mainClient, sideClient)

		sidePool := sidecar.New(cfg, sideClient)
		sidePool.SetMainClient(mainClient)
		sidePool.SetDecider(decider)

		if sess != nil {
			sess.SetClient(mainClient)
			sess.SetSidecarClient(sideClient)
			if nextKey := mainTargetKey(cfg); nextKey != lastMainKey {
				sess.ResetCalibration()
				lastMainKey = nextKey
			}
		}
		if ag != nil {
			ag.SetClient(mainClient)
			ag.SetSidecar(sidePool)
			ag.SetVisionRole(visionRole)
			ag.SetRabbitVision(fastVClient, fastVModel)
			ag.SetEmbeddingClient(embedClient)
			ag.SetDecider(decider)
		}
		if perm != nil {
			if decider != nil && decider.Enabled() {
				perm.SetSafetyDecider(decider)
			} else {
				perm.SetSafetyDecider(nil)
			}
		}
		if reg != nil {
			if sub, ok := reg.Get("SubAgent").(*tools.SubAgentTool); ok {
				sub.SetClient(mainClient)
				sub.SetFastClient(fastClient, fastModel)
			}
			if sw != nil {
				mainEP, speedEP := swarmEndpoints(cfg, mainClient, fastClient, fastModel)
				sw.Rewire(mainEP, speedEP)
			}
			if di, ok := reg.Get("DescribeImage").(*tools.DescribeImageTool); ok {
				di.Rewire(mainClient, sidePool, visionRole)
				di.SetFastVision(fastVClient, fastVModel)
			}
			if sc, ok := reg.Get("Screenshot").(*tools.ScreenshotTool); ok {
				sc.Rewire(mainClient, sidePool, visionRole)
				sc.SetFastVision(fastVClient, fastVModel)
			}
		}
		if slashCtx != nil {
			slashCtx.Client = mainClient
			slashCtx.Models = mainClient
			if provider, ok := cfg.Provider(config.DefaultProviderName); ok {
				slashCtx.DefaultLister = slash.ProviderClient(provider)
			} else {
				slashCtx.DefaultLister = nil
			}
		}
		if uiBox != nil {
			if ui := uiBox.Get(); ui != nil {
				syncUIStatus(ui, cfg, ag, sess)
			}
		}
	}
}
