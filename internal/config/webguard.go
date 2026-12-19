package config

// WebGuardConfig controls the experimental web-content guard applied to
// fetched web pages and API responses before they reach the model. Precedence
// follows the global settings order: defaults < config file < env < CLI.
type WebGuardConfig struct {
	// Enabled turns sanitization and untrusted-content framing on. It defaults
	// to true so a session is protected unless explicitly disabled.
	Enabled bool
}

const defaultWebGuardEnabled = true
