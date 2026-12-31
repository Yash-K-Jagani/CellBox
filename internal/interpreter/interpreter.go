package interpreter

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"cellbox/internal/pool"
	"cellbox/internal/sandbox"
)

// CodeRequest specifies a code snippet to execute in a supported runtime.
type CodeRequest struct {
	Language  string        `json:"language"`
	Code      string        `json:"code"`
	SandboxID string        `json:"sandbox_id,omitempty"`
	Timeout   time.Duration `json:"timeout,omitempty"`
}

// CodeResult contains the execution outcome of a code snippet.
type CodeResult struct {
	SandboxID string        `json:"sandbox_id"`
	Language  string        `json:"language"`
	ExitCode  int           `json:"exit_code"`
	Stdout     string        `json:"stdout"`
	Stderr     string        `json:"stderr"`
	Duration   time.Duration `json:"duration"`
	DurationMS int64         `json:"duration_ms"`
	TimedOut   bool          `json:"timed_out"`
}

// LanguageInfo describes a supported language runtime.
type LanguageInfo struct {
	Name     string   `json:"name"`
	Aliases  []string `json:"aliases,omitempty"`
	Compiled bool     `json:"compiled"`
}

type langSpec struct {
	canonical string
	ext       string
	compiled  bool
	cmd       func(scriptPath string, isWinLocal bool) []string
	inlineCmd func(code string) []string
	prepCode  func(code string) string
}

var languages = map[string]langSpec{
	"python": {
		canonical: "python",
		ext:       ".py",
		cmd:       func(p string, _ bool) []string { return []string{"python3", "-u", p} },
		inlineCmd: func(c string) []string { return []string{"python3", "-u", "-c", c} },
	},
	"py": {
		canonical: "python",
		ext:       ".py",
		cmd:       func(p string, _ bool) []string { return []string{"python3", "-u", p} },
		inlineCmd: func(c string) []string { return []string{"python3", "-u", "-c", c} },
	},
	"javascript": {
		canonical: "javascript",
		ext:       ".js",
		cmd:       func(p string, _ bool) []string { return []string{"node", p} },
		inlineCmd: func(c string) []string { return []string{"node", "-e", c} },
	},
	"js": {
		canonical: "javascript",
		ext:       ".js",
		cmd:       func(p string, _ bool) []string { return []string{"node", p} },
		inlineCmd: func(c string) []string { return []string{"node", "-e", c} },
	},
	"node": {
		canonical: "javascript",
		ext:       ".js",
		cmd:       func(p string, _ bool) []string { return []string{"node", p} },
		inlineCmd: func(c string) []string { return []string{"node", "-e", c} },
	},
	"typescript": {
		canonical: "typescript",
		ext:       ".ts",
		cmd:       func(p string, _ bool) []string { return []string{"node", p} },
	},
	"ts": {
		canonical: "typescript",
		ext:       ".ts",
		cmd:       func(p string, _ bool) []string { return []string{"node", p} },
	},
	"go": {
		canonical: "go",
		ext:       ".go",
		compiled:  true,
		cmd:       func(p string, _ bool) []string { return []string{"go", "run", p} },
	},
	"golang": {
		canonical: "go",
		ext:       ".go",
		compiled:  true,
		cmd:       func(p string, _ bool) []string { return []string{"go", "run", p} },
	},
	"c": {
		canonical: "c",
		ext:       ".c",
		compiled:  true,
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{"cmd", "/C", fmt.Sprintf("gcc %s -o .cellbox_c_bin.exe && .cellbox_c_bin.exe", p)}
			}
			return []string{"/bin/sh", "-c", fmt.Sprintf("gcc %s -o .cellbox_c_bin && ./.cellbox_c_bin", p)}
		},
	},
	"cpp": {
		canonical: "cpp",
		ext:       ".cpp",
		compiled:  true,
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{"cmd", "/C", fmt.Sprintf("g++ -std=c++17 %s -o .cellbox_cpp_bin.exe && .cellbox_cpp_bin.exe", p)}
			}
			return []string{"/bin/sh", "-c", fmt.Sprintf("g++ -std=c++17 %s -o .cellbox_cpp_bin && ./.cellbox_cpp_bin", p)}
		},
	},
	"c++": {
		canonical: "cpp",
		ext:       ".cpp",
		compiled:  true,
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{"cmd", "/C", fmt.Sprintf("g++ -std=c++17 %s -o .cellbox_cpp_bin.exe && .cellbox_cpp_bin.exe", p)}
			}
			return []string{"/bin/sh", "-c", fmt.Sprintf("g++ -std=c++17 %s -o .cellbox_cpp_bin && ./.cellbox_cpp_bin", p)}
		},
	},
	"rust": {
		canonical: "rust",
		ext:       ".rs",
		compiled:  true,
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{"cmd", "/C", fmt.Sprintf("rustc %s -o .cellbox_rs_bin.exe && .cellbox_rs_bin.exe", p)}
			}
			return []string{"/bin/sh", "-c", fmt.Sprintf("rustc %s -o .cellbox_rs_bin && ./.cellbox_rs_bin", p)}
		},
	},
	"rs": {
		canonical: "rust",
		ext:       ".rs",
		compiled:  true,
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{"cmd", "/C", fmt.Sprintf("rustc %s -o .cellbox_rs_bin.exe && .cellbox_rs_bin.exe", p)}
			}
			return []string{"/bin/sh", "-c", fmt.Sprintf("rustc %s -o .cellbox_rs_bin && ./.cellbox_rs_bin", p)}
		},
	},
	"java": {
		canonical: "java",
		ext:       ".java",
		compiled:  true,
		cmd:       func(p string, _ bool) []string { return []string{"java", p} },
	},
	"ruby": {
		canonical: "ruby",
		ext:       ".rb",
		cmd:       func(p string, _ bool) []string { return []string{"ruby", p} },
		inlineCmd: func(c string) []string { return []string{"ruby", "-e", c} },
	},
	"rb": {
		canonical: "ruby",
		ext:       ".rb",
		cmd:       func(p string, _ bool) []string { return []string{"ruby", p} },
		inlineCmd: func(c string) []string { return []string{"ruby", "-e", c} },
	},
	"php": {
		canonical: "php",
		ext:       ".php",
		cmd:       func(p string, _ bool) []string { return []string{"php", p} },
		prepCode: func(c string) string {
			if !strings.Contains(c, "<?php") {
				return "<?php\n" + c
			}
			return c
		},
	},
	"perl": {
		canonical: "perl",
		ext:       ".pl",
		cmd:       func(p string, _ bool) []string { return []string{"perl", p} },
		inlineCmd: func(c string) []string { return []string{"perl", "-e", c} },
	},
	"pl": {
		canonical: "perl",
		ext:       ".pl",
		cmd:       func(p string, _ bool) []string { return []string{"perl", p} },
		inlineCmd: func(c string) []string { return []string{"perl", "-e", c} },
	},
	"powershell": {
		canonical: "powershell",
		ext:       ".ps1",
		cmd:       func(p string, _ bool) []string { return []string{"pwsh", "-NoProfile", "-NonInteractive", "-File", p} },
		inlineCmd: func(c string) []string { return []string{"pwsh", "-NoProfile", "-NonInteractive", "-Command", c} },
	},
	"pwsh": {
		canonical: "powershell",
		ext:       ".ps1",
		cmd:       func(p string, _ bool) []string { return []string{"pwsh", "-NoProfile", "-NonInteractive", "-File", p} },
		inlineCmd: func(c string) []string { return []string{"pwsh", "-NoProfile", "-NonInteractive", "-Command", c} },
	},
	"bash": {
		canonical: "bash",
		ext:       ".sh",
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{resolveWinShell("bash"), "--norc", "--noprofile", p}
			}
			return []string{"bash", "--norc", "--noprofile", p}
		},
	},
	"sh": {
		canonical: "sh",
		ext:       ".sh",
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{resolveWinShell("sh"), p}
			}
			return []string{"/bin/sh", p}
		},
	},
	"sql": {
		canonical: "sql",
		ext:       ".sql",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import sqlite3,json,sys; con=sqlite3.connect(':memory:'); cur=con.cursor(); code=open(%q).read(); stmts=[s.strip() for s in code.split(';') if s.strip()]; last=None\nfor st in stmts:\n cur.execute(st)\n if cur.description: last=[dict(zip([d[0] for d in cur.description], r)) for r in cur.fetchall()]\nprint(json.dumps(last if last is not None else {'rows_affected': cur.rowcount}))", p)}
		},
	},
	"sqlite": {
		canonical: "sql",
		ext:       ".sql",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import sqlite3,json,sys; con=sqlite3.connect(':memory:'); cur=con.cursor(); code=open(%q).read(); stmts=[s.strip() for s in code.split(';') if s.strip()]; last=None\nfor st in stmts:\n cur.execute(st)\n if cur.description: last=[dict(zip([d[0] for d in cur.description], r)) for r in cur.fetchall()]\nprint(json.dumps(last if last is not None else {'rows_affected': cur.rowcount}))", p)}
		},
	},
	"awk": {
		canonical: "awk",
		ext:       ".awk",
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{resolveWinShell("awk"), "-f", p}
			}
			return []string{"awk", "-f", p}
		},
	},
	"sed": {
		canonical: "sed",
		ext:       ".sed",
		cmd: func(p string, isWinLocal bool) []string {
			if isWinLocal {
				return []string{resolveWinShell("sed"), "-f", p}
			}
			return []string{"sed", "-f", p}
		},
	},
	"csharp": {
		canonical: "csharp",
		ext:       ".cs",
		compiled:  true,
		cmd: func(p string, _ bool) []string {
			return []string{"dotnet", "script", p}
		},
	},
	"cs": {
		canonical: "csharp",
		ext:       ".cs",
		compiled:  true,
		cmd: func(p string, _ bool) []string {
			return []string{"dotnet", "script", p}
		},
	},
	"markdown": {
		canonical: "markdown",
		ext:       ".md",
		inlineCmd: func(c string) []string {
			return []string{"python3", "-c", fmt.Sprintf("import html,re,sys; s=%q; s=re.sub(r'^### (.+)$',r'<h3>\\1</h3>',s,flags=re.M); s=re.sub(r'^## (.+)$',r'<h2>\\1</h2>',s,flags=re.M); s=re.sub(r'^# (.+)$',r'<h1>\\1</h1>',s,flags=re.M); s=re.sub(r'\\*\\*(.+?)\\*\\*',r'<b>\\1</b>',s); print(s)", c)}
		},
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import re; s=open(%q).read(); s=re.sub(r'^# (.+)$',r'<h1>\\1</h1>',s,flags=re.M); print(s)", p)}
		},
	},
	"math": {
		canonical: "math",
		ext:       ".txt",
		inlineCmd: func(c string) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,math; print(json.dumps({'result': eval(%q, {'__builtins__':{},'math':math,'sqrt':math.sqrt,'pi':math.pi})}))", c)}
		},
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,math; print(json.dumps({'result': eval(open(%q).read().strip(), {'__builtins__':{},'math':math,'sqrt':math.sqrt,'pi':math.pi})}))", p)}
		},
	},
	"regex": {
		canonical: "regex",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,re; lines=open(%q).read().split('\\n',1); m=[x.group(0) for x in re.finditer(lines[0], lines[1] if len(lines)>1 else '')]; print(json.dumps({'count':len(m),'matches':m}))", p)}
		},
	},
	"csv": {
		canonical: "csv",
		ext:       ".csv",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import csv,json; rows=list(csv.DictReader(open(%q))); print(json.dumps({'count':len(rows),'rows':rows}))", p)}
		},
	},
	"json": {
		canonical: "json",
		ext:       ".json",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json; print(json.dumps(json.load(open(%q)), indent=2))", p)}
		},
	},
	"jq": {
		canonical: "json",
		ext:       ".json",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json; print(json.dumps(json.load(open(%q)), indent=2))", p)}
		},
	},
	"toml": {
		canonical: "toml",
		ext:       ".toml",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,tomllib; print(json.dumps(tomllib.load(open(%q,'rb')), indent=2))", p)}
		},
	},
	"xml": {
		canonical: "xml",
		ext:       ".xml",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,xml.etree.ElementTree as ET\ndef node(e):\n d={'tag':e.tag}\n if e.attrib: d['attrs']=e.attrib\n t=(e.text or '').strip()\n if t: d['text']=t\n ch=[node(c) for c in e]\n if ch: d['children']=ch\n return d\nprint(json.dumps(node(ET.parse(%q).getroot()),indent=2))", p)}
		},
	},
	"diff": {
		canonical: "diff",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import difflib; parts=open(%q).read().split('---CELLBOX_DIFF---',1); print(''.join(difflib.unified_diff(parts[0].splitlines(True), (parts[1] if len(parts)>1 else '').splitlines(True), 'a', 'b')))", p)}
		},
	},
	"ini": {
		canonical: "ini",
		ext:       ".ini",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import configparser,json; cp=configparser.ConfigParser(); cp.read(%q); print(json.dumps({s:dict(cp[s]) for s in cp.sections()}, indent=2))", p)}
		},
	},
	"crypto": {
		canonical: "crypto",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import hashlib,json; lines=open(%q).read().split('\\n',1); print(json.dumps({'sha256':hashlib.sha256((lines[1] if len(lines)>1 else '').encode()).hexdigest()}))", p)}
		},
	},
	"html": {
		canonical: "html",
		ext:       ".html",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import re; print(re.sub(r'(?is)<script.*?>.*?</script>','',open(%q).read()).strip())", p)}
		},
	},
	"base64": {
		canonical: "base64",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import base64; print(base64.b64encode(open(%q,'rb').read()).decode())", p)}
		},
	},
	"url": {
		canonical: "url",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,urllib.parse as u; p=u.urlparse(open(%q).read().strip()); print(json.dumps({'scheme':p.scheme,'host':p.netloc,'path':p.path,'query':p.query}))", p)}
		},
	},
	"jwt": {
		canonical: "jwt",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import base64,json; parts=open(%q).read().strip().split('.'); print(json.dumps([json.loads(base64.urlsafe_b64decode(x+'==')) for x in parts[:2]],indent=2))", p)}
		},
	},
	"uuid": {
		canonical: "uuid",
		ext:       ".txt",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", "import uuid; print(uuid.uuid4())"}
		},
	},
	"yaml": {
		canonical: "yaml",
		ext:       ".yaml",
		cmd: func(p string, _ bool) []string {
			return []string{"python3", "-c", fmt.Sprintf("import json,yaml; print(json.dumps(yaml.safe_load(open(%q)),indent=2))", p)}
		},
	},
}

func resolveWinShell(name string) string {
	for _, dir := range []string{`C:\Program Files\Git\bin\`, `C:\Program Files\Git\usr\bin\`} {
		p := dir + name + ".exe"
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return name
}

// SupportedLanguages returns metadata for all supported interpreter languages.
func SupportedLanguages() []LanguageInfo {
	byCanon := make(map[string]*LanguageInfo)
	for k, spec := range languages {
		info, ok := byCanon[spec.canonical]
		if !ok {
			info = &LanguageInfo{Name: spec.canonical, Compiled: spec.compiled}
			byCanon[spec.canonical] = info
		}
		if k != spec.canonical {
			info.Aliases = append(info.Aliases, k)
		}
	}
	out := make([]LanguageInfo, 0, len(byCanon))
	for _, info := range byCanon {
		sort.Strings(info.Aliases)
		out = append(out, *info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Runner executes code snippets inside sandboxes (ephemeral or persistent).
type Runner struct {
	mgr          *sandbox.Manager
	pool         *pool.Pool
	fastPool     *FastPool
	compileCache *CompileCache
}

// NewRunner creates a code interpreter Runner. pool may be nil.
func NewRunner(mgr *sandbox.Manager, p *pool.Pool) *Runner {
	return &Runner{mgr: mgr, pool: p}
}

// SetFastPool attaches a pre-warmed worker pool for sub-10ms ephemeral execution.
func (r *Runner) SetFastPool(fp *FastPool) {
	r.fastPool = fp
}

// SetCompileCache attaches a content-addressed binary cache for compiled languages.
func (r *Runner) SetCompileCache(cc *CompileCache) {
	r.compileCache = cc
}

// Run executes a code snippet and returns structured output.
func (r *Runner) Run(ctx context.Context, req CodeRequest) (*CodeResult, error) {
	spec, ok := languages[req.Language]
	if !ok {
		langKey := strings.ToLower(strings.TrimSpace(req.Language))
		spec, ok = languages[langKey]
		if !ok {
			return nil, fmt.Errorf("%w: unsupported language %q", sandbox.ErrInvalidRequest, req.Language)
		}
	}
	if req.Code == "" || (req.Code[0] <= ' ' && strings.TrimSpace(req.Code) == "") {
		return nil, fmt.Errorf("%w: code must not be empty", sandbox.ErrInvalidRequest)
	}

	sbID := req.SandboxID
	ephemeral := sbID == ""
	drvName := r.mgr.Driver().Name()
	if ephemeral {
		if res, handled := evalNativeFast(spec.canonical, req.Code); handled {
			return res, nil
		}
	}
	if ephemeral && (drvName == "local" || drvName == "osbox") {
		if r.fastPool != nil {
			if res, handled, err := r.fastPool.Run(ctx, spec.canonical, req.Code, req.Timeout); handled {
				return res, err
			}
		}
		if r.compileCache != nil {
			if res, handled, err := r.compileCache.Run(ctx, spec.canonical, req.Code, req.Timeout); handled {
				return res, err
			}
		}
	}
	if ephemeral {
		cfg := sandbox.SandboxConfig{Profile: sandbox.ProfileCoding}
		var sb *sandbox.Sandbox
		var err error
		if r.pool != nil {
			sb, err = r.pool.Acquire(ctx, cfg)
		} else {
			sb, err = r.mgr.Create(ctx, cfg)
		}
		if err != nil {
			return nil, err
		}
		sbID = sb.ID
		defer func() {
			go func(id string) {
				if r.pool != nil {
					_ = r.pool.Release(context.Background(), id)
				} else {
					_ = r.mgr.Destroy(context.Background(), id)
				}
			}(sbID)
		}()
	}

	code := req.Code
	if spec.prepCode != nil {
		code = spec.prepCode(code)
	}

	isWinLocal := runtime.GOOS == "windows" && (drvName == "local" || drvName == "osbox")
	var cmd []string
	if spec.inlineCmd != nil && len(code) <= 4096 && !strings.ContainsRune(code, 0) {
		cmd = spec.inlineCmd(code)
	} else {
		scriptName := fmt.Sprintf("cellbox_run_%d%s", time.Now().UnixNano(), spec.ext)
		if spec.canonical == "java" {
			// Single-file Java execution works cleanest with Main.java or .java filename.
			scriptName = fmt.Sprintf("CellBoxRun_%d.java", time.Now().UnixNano())
		}
		scriptPath := "/workspace/" + scriptName
		if err := r.mgr.WriteFile(ctx, sbID, scriptPath, []byte(code), 0o600); err != nil {
			return nil, fmt.Errorf("write code file: %w", err)
		}
		cmd = spec.cmd(scriptName, isWinLocal)
	}

	timeout := req.Timeout
	if timeout <= 0 && spec.compiled {
		timeout = 60 * time.Second
	}

	execRes, err := r.mgr.Exec(ctx, sbID, sandbox.ExecRequest{
		Cmd:     cmd,
		WorkDir: sandbox.DefaultWorkspaceDir,
		Timeout: timeout,
	})
	if err != nil {
		return nil, err
	}

	return &CodeResult{
		SandboxID:  sbID,
		Language:   spec.canonical,
		ExitCode:   execRes.ExitCode,
		Stdout:     execRes.Stdout,
		Stderr:     execRes.Stderr,
		Duration:   execRes.Duration,
		DurationMS: execRes.Duration.Milliseconds(),
		TimedOut:   execRes.TimedOut,
	}, nil
}
