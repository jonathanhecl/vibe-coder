package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSaveModelSettingsPersistsSkillsDirs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vibe-coder.env")
	initial := "# keep me\n" +
		"SKILLS_DIRS=/old/a\n" +
		"UNRELATED_KEY=keepme\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	dirs := []string{"/new/one", "/new/two"}
	cfg := &Config{ConfigFile: path, SkillsDirs: dirs}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "# keep me") || !strings.Contains(content, "UNRELATED_KEY=keepme") {
		t.Fatalf("unrelated keys/comments lost:\n%s", content)
	}
	if strings.Contains(content, "/old/a") {
		t.Fatalf("stale SKILLS_DIRS survived:\n%s", content)
	}
	sep := string(os.PathListSeparator)
	parsed := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		parsed[k] = strings.Trim(v, `"`)
	}
	if parsed["SKILLS_DIRS"] != strings.Join(dirs, sep) {
		t.Fatalf("SKILLS_DIRS=%q, want %q", parsed["SKILLS_DIRS"], strings.Join(dirs, sep))
	}

	// Reload through the file parser.
	reloaded := &Config{}
	if err := applyConfigFile(reloaded, path); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.SkillsDirs) != 2 || reloaded.SkillsDirs[0] != dirs[0] || reloaded.SkillsDirs[1] != dirs[1] {
		t.Fatalf("reloaded SkillsDirs=%v", reloaded.SkillsDirs)
	}
}

func TestSaveModelSettingsPersistsSoul(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vibe-coder.env")
	cfg := &Config{ConfigFile: path, Soul: "Eres feliz y entusiasta."}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "SOUL=Eres feliz y entusiasta.") {
		t.Fatalf("expected SOUL in the config, got:\n%s", raw)
	}
	reloaded := &Config{}
	if err := applyConfigFile(reloaded, path); err != nil {
		t.Fatal(err)
	}
	if reloaded.Soul != cfg.Soul {
		t.Fatalf("reloaded Soul=%q, want %q", reloaded.Soul, cfg.Soul)
	}
}

func TestSaveModelSettingsKeepsSoulOutOfTemporalAndIsolated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vibe-coder.env")
	if err := os.WriteFile(path, []byte("SOUL=old default\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Temporal runs never persist the soul.
	temporal := &Config{ConfigFile: path, Soul: "new", Temporal: true}
	if err := SaveModelSettings(temporal); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SOUL=new") || !strings.Contains(string(raw), "SOUL=old default") {
		t.Fatalf("temporal save must leave the config soul alone, got:\n%s", raw)
	}

	// Isolated runs keep it in the session unless --global is explicit.
	isolated := &Config{ConfigFile: path, Soul: "local", Isolated: true}
	if err := SaveModelSettings(isolated); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SOUL=local") || !strings.Contains(string(raw), "SOUL=old default") {
		t.Fatalf("isolated save must leave the config soul alone, got:\n%s", raw)
	}
	if err := SaveModelSettingsGlobal(isolated); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "SOUL=local") {
		t.Fatalf("--global must write the soul, got:\n%s", raw)
	}
}

func TestSaveModelSettingsClearsSkillsDirs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vibe-coder.env")
	if err := os.WriteFile(path, []byte("SKILLS_DIRS=/old/a\n# stay\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{ConfigFile: path}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SKILLS_DIRS") {
		t.Fatalf("empty SkillsDirs should remove the key:\n%s", raw)
	}
	if !strings.Contains(string(raw), "# stay") {
		t.Fatalf("comment lost:\n%s", raw)
	}
}

func TestMigrateLegacyJevstyleConfig(t *testing.T) {
	tests := []struct {
		name               string
		initial            string
		args               []string
		env                map[string]string
		symlinkTarget      string
		wantErr            bool
		wantChanged        bool
		wantMigratedFrom   string
		wantMigratedEp     string
		wantRemovedKeys    []string
		wantDecisionEp     string
		wantDecisionModel  string
		wantLegacyFileKeys []string
		wantReloadLegacy   bool
		wantFileContains   []string
		wantFileOmit       []string
	}{
		{
			name:             "migrates unquoted endpoint and preserves comments",
			initial:          "# header comment\nMODEL=qwen3:8b\nJEVSTYLE_V3_ENDPOINT=http://legacy:8765\nUNRELATED=keep\n",
			wantChanged:      true,
			wantMigratedFrom: "JEVSTYLE_V3_ENDPOINT",
			wantMigratedEp:   "http://legacy:8765",
			wantDecisionEp:   "http://legacy:8765",
			wantFileContains: []string{"# header comment", "MODEL=qwen3:8b", "DECISION_ENDPOINT=http://legacy:8765", "UNRELATED=keep"},
			wantFileOmit:     []string{"JEVSTYLE_V3_ENDPOINT"},
		},
		{
			name:             "migrates quoted endpoint",
			initial:          "JEVSTYLE_V3_ENDPOINT=\"http://quoted:8765\"\n",
			wantChanged:      true,
			wantMigratedFrom: "JEVSTYLE_V3_ENDPOINT",
			wantMigratedEp:   "http://quoted:8765",
			wantDecisionEp:   "http://quoted:8765",
			wantFileContains: []string{"DECISION_ENDPOINT=http://quoted:8765"},
			wantFileOmit:     []string{"JEVSTYLE_V3_ENDPOINT"},
		},
		{
			name:             "removes JEVSTYLE_MODEL without setting DecisionModel",
			initial:          "JEVSTYLE_MODEL=old-chat-model\nJEV_STYLE_MODEL=another\nMODEL=main\n",
			wantChanged:      true,
			wantRemovedKeys:  []string{"JEVSTYLE_MODEL", "JEV_STYLE_MODEL"},
			wantFileContains: []string{"MODEL=main"},
			wantFileOmit:     []string{"JEVSTYLE_MODEL", "JEV_STYLE_MODEL", "DECISION_MODEL"},
		},
		{
			name:             "mixed endpoint and model",
			initial:          "JEVSTYLE_MODEL=old-model\nJEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			wantChanged:      true,
			wantMigratedFrom: "JEVSTYLE_V3_ENDPOINT",
			wantMigratedEp:   "http://legacy:8765",
			wantRemovedKeys:  []string{"JEVSTYLE_MODEL"},
			wantDecisionEp:   "http://legacy:8765",
			wantFileContains: []string{"DECISION_ENDPOINT=http://legacy:8765"},
			wantFileOmit:     []string{"JEVSTYLE_MODEL", "JEVSTYLE_V3_ENDPOINT", "DECISION_MODEL"},
		},
		{
			name:             "existing DECISION_ENDPOINT prevents overwrite",
			initial:          "DECISION_ENDPOINT=http://current:8765\nJEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			wantChanged:      true,
			wantRemovedKeys:  []string{"JEVSTYLE_V3_ENDPOINT"},
			wantDecisionEp:   "http://current:8765",
			wantFileContains: []string{"DECISION_ENDPOINT=http://current:8765"},
			wantFileOmit:     []string{"JEVSTYLE_V3_ENDPOINT", "http://legacy:8765"},
		},
		{
			name:              "existing ROLE_DECISION_MODEL prevents endpoint migration",
			initial:           "ROLE_DECISION_MODEL=tev1:0.8b\nJEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			wantChanged:       true,
			wantRemovedKeys:   []string{"JEVSTYLE_V3_ENDPOINT"},
			wantDecisionModel: "tev1:0.8b",
			wantFileContains:  []string{"ROLE_DECISION_MODEL=tev1:0.8b"},
			wantFileOmit:      []string{"JEVSTYLE_V3_ENDPOINT", "DECISION_ENDPOINT"},
		},
		{
			name:             "duplicate legacy endpoints keep last non-empty value once",
			initial:          "JEVSTYLE_V3_ENDPOINT=http://first:8765\nJEV_STYLE_V3_ENDPOINT=http://second:8765\n",
			wantChanged:      true,
			wantMigratedFrom: "JEV_STYLE_V3_ENDPOINT",
			wantMigratedEp:   "http://second:8765",
			wantRemovedKeys:  []string{"JEVSTYLE_V3_ENDPOINT"},
			wantDecisionEp:   "http://second:8765",
			wantFileContains: []string{"DECISION_ENDPOINT=http://second:8765"},
			wantFileOmit:     []string{"JEVSTYLE_V3_ENDPOINT", "JEV_STYLE_V3_ENDPOINT", "http://first:8765"},
		},
		{
			name:            "empty legacy endpoint is dropped without empty DECISION_ENDPOINT",
			initial:         "JEVSTYLE_V3_ENDPOINT=\nMODEL=main\n",
			wantChanged:     true,
			wantRemovedKeys: []string{"JEVSTYLE_V3_ENDPOINT"},
			wantFileOmit:    []string{"JEVSTYLE_V3_ENDPOINT", "DECISION_ENDPOINT"},
		},
		{
			name:               "temporal run skips rewrite and keeps file intact",
			initial:            "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			args:               []string{"--temporal"},
			wantChanged:        false,
			wantLegacyFileKeys: []string{"JEVSTYLE_V3_ENDPOINT"},
			wantReloadLegacy:   true,
			wantFileContains:   []string{"JEVSTYLE_V3_ENDPOINT=http://legacy:8765"},
			wantFileOmit:       []string{"DECISION_ENDPOINT"},
		},
		{
			name:               "isolated run skips rewrite and keeps file intact",
			initial:            "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			args:               []string{"--isolated"},
			wantChanged:        false,
			wantLegacyFileKeys: []string{"JEVSTYLE_V3_ENDPOINT"},
			wantReloadLegacy:   true,
			wantFileContains:   []string{"JEVSTYLE_V3_ENDPOINT=http://legacy:8765"},
			wantFileOmit:       []string{"DECISION_ENDPOINT"},
		},
		{
			name:             "env override wins over migrated file endpoint",
			initial:          "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			env:              map[string]string{"VIBE_CODER_DECISION_ENDPOINT": "http://env:9000"},
			wantChanged:      true,
			wantMigratedFrom: "JEVSTYLE_V3_ENDPOINT",
			wantMigratedEp:   "http://legacy:8765",
			wantDecisionEp:   "http://env:9000",
			wantFileContains: []string{"DECISION_ENDPOINT=http://legacy:8765"},
			wantFileOmit:     []string{"JEVSTYLE_V3_ENDPOINT"},
		},
		{
			name:              "cli decision-model override wins over migrated file endpoint",
			initial:           "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			args:              []string{"--decision-model", "tev1:0.8b"},
			wantChanged:       true,
			wantMigratedFrom:  "JEVSTYLE_V3_ENDPOINT",
			wantMigratedEp:    "http://legacy:8765",
			wantDecisionModel: "tev1:0.8b",
			wantFileContains:  []string{"DECISION_ENDPOINT=http://legacy:8765"},
			wantFileOmit:      []string{"JEVSTYLE_V3_ENDPOINT"},
		},
		{
			name:          "symlink config file returns error without modifying target",
			symlinkTarget: "JEVSTYLE_V3_ENDPOINT=http://legacy:8765\n",
			wantErr:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("HOME", tmp)
			t.Setenv("LOCALAPPDATA", tmp)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			cfgPath := filepath.Join(tmp, "vibe-coder.env")
			if tt.symlinkTarget != "" {
				targetPath := filepath.Join(tmp, "target.env")
				if err := os.WriteFile(targetPath, []byte(tt.symlinkTarget), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(targetPath, cfgPath); err != nil {
					t.Skipf("symlink unsupported: %v", err)
				}
				cfg := &Config{
					ConfigFile:             cfgPath,
					LegacyJevstyle:         true,
					LegacyJevstyleFileKeys: []string{"JEVSTYLE_V3_ENDPOINT"},
				}
				_, err := MigrateLegacyJevstyleConfig(cfg)
				if err == nil {
					t.Fatal("expected symlink migration error")
				}
				gotTarget, readErr := os.ReadFile(targetPath)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if string(gotTarget) != tt.symlinkTarget {
					t.Fatalf("symlink target was modified:\n%s", string(gotTarget))
				}
				return
			}

			if err := os.WriteFile(cfgPath, []byte(tt.initial), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("VIBE_CODER_CONFIG", cfgPath)

			cfg, err := Load(tt.args)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			res, err := MigrateLegacyJevstyleConfig(cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("MigrateLegacyJevstyleConfig error = %v, wantErr %v", err, tt.wantErr)
			}
			if res.Changed != tt.wantChanged {
				t.Fatalf("Changed = %v, want %v", res.Changed, tt.wantChanged)
			}
			if res.MigratedFromKey != tt.wantMigratedFrom {
				t.Fatalf("MigratedFromKey = %q, want %q", res.MigratedFromKey, tt.wantMigratedFrom)
			}
			if res.MigratedEndpoint != tt.wantMigratedEp {
				t.Fatalf("MigratedEndpoint = %q, want %q", res.MigratedEndpoint, tt.wantMigratedEp)
			}
			if !reflect.DeepEqual(res.RemovedKeys, tt.wantRemovedKeys) {
				t.Fatalf("RemovedKeys = %v, want %v", res.RemovedKeys, tt.wantRemovedKeys)
			}
			if cfg.DecisionEndpoint != tt.wantDecisionEp {
				t.Fatalf("cfg.DecisionEndpoint = %q, want %q", cfg.DecisionEndpoint, tt.wantDecisionEp)
			}
			if cfg.DecisionModel != tt.wantDecisionModel {
				t.Fatalf("cfg.DecisionModel = %q, want %q", cfg.DecisionModel, tt.wantDecisionModel)
			}
			if !reflect.DeepEqual(cfg.LegacyJevstyleFileKeys, tt.wantLegacyFileKeys) {
				t.Fatalf("cfg.LegacyJevstyleFileKeys = %v, want %v", cfg.LegacyJevstyleFileKeys, tt.wantLegacyFileKeys)
			}

			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			content := string(raw)
			for _, want := range tt.wantFileContains {
				if !strings.Contains(content, want) {
					t.Fatalf("expected %q in config file:\n%s", want, content)
				}
			}
			for _, omit := range tt.wantFileOmit {
				if strings.Contains(content, omit) {
					t.Fatalf("unexpected %q in config file:\n%s", omit, content)
				}
			}
			if strings.Count(content, "DECISION_ENDPOINT=") > 1 {
				t.Fatalf("duplicate DECISION_ENDPOINT in config file:\n%s", content)
			}

			reloaded, err := Load(tt.args)
			if err != nil {
				t.Fatalf("reload Load: %v", err)
			}
			if reloaded.LegacyJevstyle != tt.wantReloadLegacy {
				t.Fatalf("reloaded.LegacyJevstyle = %v, want %v", reloaded.LegacyJevstyle, tt.wantReloadLegacy)
			}
		})
	}
}

func TestSaveModelSettingsDropsLegacyJevstyleKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vibe-coder.env")
	initial := strings.Join([]string{
		"# keep comment",
		"UNRELATED=keep",
		"JEVSTYLE_MODEL=old1",
		"JEV_STYLE_MODEL=old2",
		"JEVSTYLE_V3_ENDPOINT=http://legacy1:8765",
		"JEV_STYLE_V3_ENDPOINT=http://legacy2:8765",
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{ConfigFile: path, Model: "qwen3:8b", OllamaHost: "http://localhost:11434"}
	if err := SaveModelSettings(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "# keep comment") || !strings.Contains(content, "UNRELATED=keep") {
		t.Fatalf("expected comments/unrelated keys preserved:\n%s", content)
	}
	for _, legacyKey := range []string{"JEVSTYLE_MODEL", "JEV_STYLE_MODEL", "JEVSTYLE_V3_ENDPOINT", "JEV_STYLE_V3_ENDPOINT"} {
		if strings.Contains(content, legacyKey) {
			t.Fatalf("legacy key %s survived SaveModelSettings:\n%s", legacyKey, content)
		}
	}
}
