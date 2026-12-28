package main

import (
	"strings"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/config"
	"github.com/jonathanhecl/vibe-coder/internal/llm"
	"github.com/jonathanhecl/vibe-coder/internal/swarm"
	"github.com/jonathanhecl/vibe-coder/internal/tui"
)

func swarmEndpoints(cfg *config.Config, mainClient, fastClient llm.Client, fastModel string) (mainEP, speedEP swarm.ModelEndpoint) {
	mainURL := ""
	mainModel := ""
	speedURL := ""
	if cfg != nil {
		mainURL = cfg.EffectiveModelEndpoint()
		mainModel = cfg.Model
		if cfg.RoleInUse(config.RoleRabbit) {
			if provider, ok := cfg.RoleProvider(config.RoleRabbit); ok && strings.TrimSpace(provider.Endpoint) != "" {
				speedURL = strings.TrimSpace(provider.Endpoint)
			}
		}
		if speedURL == "" {
			speedURL = cfg.EffectiveSidecarEndpoint()
		}
		if speedURL == "" {
			speedURL = mainURL
		}
	}
	mainEP = swarm.ModelEndpoint{
		Client:      mainClient,
		Model:       mainModel,
		EndpointKey: mainURL,
		Label:       "main",
	}
	if fastClient != nil && strings.TrimSpace(fastModel) != "" {
		speedEP = swarm.ModelEndpoint{
			Client:      fastClient,
			Model:       strings.TrimSpace(fastModel),
			EndpointKey: speedURL,
			Label:       "speed",
		}
	}
	return mainEP, speedEP
}

func buildSwarmManager(cfg *config.Config, mainClient, fastClient llm.Client, fastModel string, uiBox *uiHolder) *swarm.Manager {
	mainEP, speedEP := swarmEndpoints(cfg, mainClient, fastClient, fastModel)
	return swarm.NewManager(swarm.Config{
		AppCfg: cfg,
		Main:   mainEP,
		Speed:  speedEP,
		Prober: swarm.NewProber(),
		Observer: func(snap swarm.Snapshot) {
			if uiBox == nil {
				return
			}
			ui := uiBox.Get()
			if ui == nil {
				return
			}
			reporter, ok := ui.(tui.SwarmReporter)
			if !ok {
				return
			}
			now := time.Now()
			workers := make([]tui.SwarmWorkerView, 0, len(snap.Workers))
			for _, w := range snap.Workers {
				workers = append(workers, tui.SwarmWorkerView{
					ID:       w.ID,
					Role:     string(w.Role),
					ModelTag: w.ModelName,
					Title:    w.Title,
					State:    string(w.State),
					Activity: w.Activity,
					Elapsed:  w.Elapsed(now),
					Isolated: w.Isolated,
				})
			}
			reporter.ShowSwarm(tui.SwarmSnapshot{
				Goal:        snap.Goal,
				Active:      snap.Active,
				Profile:     snap.Profile,
				PlanNote:    snap.PlanNote,
				Phase:       snap.Phase,
				TotalPhases: snap.TotalPhases,
				Done:        snap.DoneCount,
				Total:       snap.TotalCount,
				Failed:      snap.FailedCount,
				Elapsed:     snap.Elapsed(now),
				Workers:     workers,
			})
		},
	})
}
