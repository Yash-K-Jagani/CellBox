package sandbox

import "time"

// Spec defines a named, reusable sandbox preset ("SpecBox" profile).
type Spec struct {
	Name           string         `json:"name"`
	Description    string         `json:"description"`
	Profile        string         `json:"profile"`
	Limits         ResourceLimits `json:"limits"`
	NetworkMode    string         `json:"network_mode"`
	AllowedDomains []string       `json:"allowed_domains,omitempty"`
	TTL            time.Duration  `json:"ttl"`
	ReadOnlyRootfs bool           `json:"read_only_rootfs"`
}

var builtinSpecs = map[string]Spec{
	"coding": {
		Name:           "coding",
		Description:    "Full coding/repo agent environment (git, bash, python3, node, ripgrep), offline by default",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 512, CPUs: 1.0, PIDsLimit: 128},
		NetworkMode:    NetworkNone,
		TTL:            30 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"python-dev": {
		Name:           "python-dev",
		Description:    "Python interpreter & package-friendly spec with PyPI allowlist egress",
		Profile:        ProfilePython,
		Limits:         ResourceLimits{MemoryMB: 1024, CPUs: 2.0, PIDsLimit: 128},
		NetworkMode:    NetworkAllowlist,
		AllowedDomains: []string{"pypi.org", "files.pythonhosted.org"},
		TTL:            30 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"node-dev": {
		Name:           "node-dev",
		Description:    "Node.js / JS spec with npm registry allowlist egress",
		Profile:        ProfileNode,
		Limits:         ResourceLimits{MemoryMB: 1024, CPUs: 2.0, PIDsLimit: 128},
		NetworkMode:    NetworkAllowlist,
		AllowedDomains: []string{"registry.npmjs.org"},
		TTL:            30 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"strict-interpreter": {
		Name:           "strict-interpreter",
		Description:    "Tightly constrained offline code-interpreter spec (256MB RAM, 0.5 CPU, 64 PIDs)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 256, CPUs: 0.5, PIDsLimit: 64},
		NetworkMode:    NetworkNone,
		TTL:            10 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"browser": {
		Name:           "browser",
		Description:    "Headless Chromium + Playwright browser automation spec (1536MB RAM, 2.0 CPU)",
		Profile:        ProfileNode,
		Limits:         ResourceLimits{MemoryMB: 1536, CPUs: 2.0, PIDsLimit: 256},
		NetworkMode:    NetworkBridge,
		TTL:            30 * time.Minute,
		ReadOnlyRootfs: false,
	},
}

// ListSpecs returns all built-in CellBox specs.
func ListSpecs() []Spec {
	order := []string{"coding", "python-dev", "node-dev", "strict-interpreter", "browser"}
	out := make([]Spec, 0, len(order))
	for _, name := range order {
		if sp, ok := builtinSpecs[name]; ok {
			out = append(out, sp)
		}
	}
	return out
}

// GetSpec returns a named built-in spec.
func GetSpec(name string) (Spec, bool) {
	sp, ok := builtinSpecs[name]
	return sp, ok
}

// ApplySpec applies a named spec to a SandboxConfig without overwriting explicit user overrides.
func ApplySpec(cfg SandboxConfig, specName string) (SandboxConfig, bool) {
	sp, ok := builtinSpecs[specName]
	if !ok {
		return cfg, false
	}
	if cfg.Profile == "" {
		cfg.Profile = sp.Profile
	}
	if cfg.NetworkMode == "" {
		cfg.NetworkMode = sp.NetworkMode
	}
	if len(cfg.AllowedDomains) == 0 && len(sp.AllowedDomains) > 0 {
		cfg.AllowedDomains = append([]string(nil), sp.AllowedDomains...)
	}
	if cfg.Limits.MemoryMB <= 0 {
		cfg.Limits.MemoryMB = sp.Limits.MemoryMB
	}
	if cfg.Limits.CPUs <= 0 {
		cfg.Limits.CPUs = sp.Limits.CPUs
	}
	if cfg.Limits.PIDsLimit <= 0 {
		cfg.Limits.PIDsLimit = sp.Limits.PIDsLimit
	}
	if cfg.TTL <= 0 {
		cfg.TTL = sp.TTL
	}
	if cfg.ReadOnlyRootfs == nil {
		ro := sp.ReadOnlyRootfs
		cfg.ReadOnlyRootfs = &ro
	}
	return cfg, true
}
