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
	"data-science": {
		Name:           "data-science",
		Description:    "Python data & ML spec (2048MB RAM, 2.0 CPU, PyPI allowlist)",
		Profile:        ProfilePython,
		Limits:         ResourceLimits{MemoryMB: 2048, CPUs: 2.0, PIDsLimit: 256},
		NetworkMode:    NetworkAllowlist,
		AllowedDomains: []string{"pypi.org", "files.pythonhosted.org"},
		TTL:            45 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"systems-cpp-rust": {
		Name:           "systems-cpp-rust",
		Description:    "High-CPU compiled toolchain spec for C, C++, Rust, and Go (2048MB RAM, 4.0 CPU)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 2048, CPUs: 4.0, PIDsLimit: 256},
		NetworkMode:    NetworkNone,
		TTL:            30 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"security-audit": {
		Name:           "security-audit",
		Description:    "Locked-down offline security analysis spec (512MB RAM, 64 PIDs, zero network)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 512, CPUs: 1.0, PIDsLimit: 64},
		NetworkMode:    NetworkNone,
		TTL:            15 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"web-scraper": {
		Name:           "web-scraper",
		Description:    "Isolated web-fetch & Playwright scraping spec (1536MB RAM, 2.0 CPU)",
		Profile:        ProfileNode,
		Limits:         ResourceLimits{MemoryMB: 1536, CPUs: 2.0, PIDsLimit: 256},
		NetworkMode:    NetworkBridge,
		TTL:            20 * time.Minute,
		ReadOnlyRootfs: false,
	},
	"sql-analytics": {
		Name:           "sql-analytics",
		Description:    "Offline SQLite, CSV, JSON, and TOML analytics spec (1024MB RAM, 2.0 CPU)",
		Profile:        ProfilePython,
		Limits:         ResourceLimits{MemoryMB: 1024, CPUs: 2.0, PIDsLimit: 64},
		NetworkMode:    NetworkNone,
		TTL:            20 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"ci-runner": {
		Name:           "ci-runner",
		Description:    "Multi-language CI/CD test runner spec (2048MB RAM, 4.0 CPU, GitHub/PyPI/npm allowlist)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 2048, CPUs: 4.0, PIDsLimit: 256},
		NetworkMode:    NetworkAllowlist,
		AllowedDomains: []string{"github.com", "*.githubusercontent.com", "pypi.org", "registry.npmjs.org"},
		TTL:            45 * time.Minute,
		ReadOnlyRootfs: true,
	},
	"gpu-ml": {
		Name:           "gpu-ml",
		Description:    "NVIDIA GPU ML/AI training & inference spec (4096MB RAM, 4.0 CPU, HuggingFace/PyPI allowlist)",
		Profile:        ProfileGPU,
		Limits:         ResourceLimits{MemoryMB: 4096, CPUs: 4.0, PIDsLimit: 256},
		NetworkMode:    NetworkAllowlist,
		AllowedDomains: []string{"huggingface.co", "*.huggingface.co", "pypi.org", "files.pythonhosted.org"},
		TTL:            60 * time.Minute,
		ReadOnlyRootfs: false,
	},
	"postgres-dev": {
		Name:           "postgres-dev",
		Description:    "Ephemeral PostgreSQL 16 database sandbox spec (1024MB RAM, 2.0 CPU, isolated network)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 1024, CPUs: 2.0, PIDsLimit: 128},
		NetworkMode:    NetworkNone,
		TTL:            45 * time.Minute,
		ReadOnlyRootfs: false,
	},
	"redis-cache": {
		Name:           "redis-cache",
		Description:    "Ephemeral Redis in-memory cache & queue sandbox spec (512MB RAM, 1.0 CPU, isolated network)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 512, CPUs: 1.0, PIDsLimit: 64},
		NetworkMode:    NetworkNone,
		TTL:            30 * time.Minute,
		ReadOnlyRootfs: false,
	},
	"vector-db": {
		Name:           "vector-db",
		Description:    "Vector embedding & RAG database sandbox spec (2048MB RAM, 2.0 CPU, PyPI/HuggingFace allowlist)",
		Profile:        ProfileCoding,
		Limits:         ResourceLimits{MemoryMB: 2048, CPUs: 2.0, PIDsLimit: 128},
		NetworkMode:    NetworkAllowlist,
		AllowedDomains: []string{"pypi.org", "huggingface.co", "*.huggingface.co"},
		TTL:            60 * time.Minute,
		ReadOnlyRootfs: false,
	},
}

// ListSpecs returns all built-in CellBox specs.
func ListSpecs() []Spec {
	order := []string{
		"coding", "python-dev", "node-dev", "strict-interpreter", "browser",
		"data-science", "systems-cpp-rust", "security-audit", "web-scraper", "sql-analytics", "ci-runner", "gpu-ml",
		"postgres-dev", "redis-cache", "vector-db",
	}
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
	if cfg.Spec == "" {
		cfg.Spec = specName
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
