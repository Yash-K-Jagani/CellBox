package interpreter

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const maxNativeCacheEntries = 1024

var (
	nativeCache      sync.Map
	nativeCacheCount atomic.Int64
)

func isPureNativeLang(lang string) bool {
	switch lang {
	case "math", "json", "csv", "ini", "crypto", "base64", "url", "yaml", "xml", "markdown", "html", "diff", "regex":
		return true
	}
	return false
}

// evalNativeFast runs pure-Go in-process evaluators for lightweight utility languages,
// avoiding subprocess/HTTP overhead (sub-50µs vs 5-15ms). Returns (res, true) if handled.
func evalNativeFast(lang, code string) (*CodeResult, bool) {
	pure := isPureNativeLang(lang) && len(code) <= 2048
	var cacheKey string
	if pure {
		cacheKey = lang + "\x00" + code
		if cached, ok := nativeCache.Load(cacheKey); ok {
			cp := *cached.(*CodeResult)
			return &cp, true
		}
	}
	res, ok := evalNativeCompute(lang, code)
	if ok && pure && nativeCacheCount.Load() < maxNativeCacheEntries {
		if _, loaded := nativeCache.LoadOrStore(cacheKey, res); !loaded {
			nativeCacheCount.Add(1)
		}
	}
	return res, ok
}

func evalNativeCompute(lang, code string) (*CodeResult, bool) {
	start := time.Now()
	switch lang {
	case "math":
		val, err := evalMathExpr(code)
		if err != nil {
			return nil, false // fallback to Python for multi-line or complex math
		}
		out := strconv.FormatFloat(val, 'g', -1, 64) + "\n"
		if val == float64(int64(val)) && !math.IsInf(val, 0) && !math.IsNaN(val) {
			out = strconv.FormatInt(int64(val), 10) + "\n"
		}
		return &CodeResult{
			SandboxID: "native-math",
			Language:  "math",
			ExitCode:  0,
			Stdout:    out,
			Duration:  time.Since(start),
		}, true

	case "json":
		trimmed := strings.TrimSpace(code)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var v any
			if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
				pretty, _ := json.MarshalIndent(v, "", "  ")
				return &CodeResult{
					SandboxID: "native-json",
					Language:  "json",
					ExitCode:  0,
					Stdout:    string(pretty) + "\n",
					Duration:  time.Since(start),
				}, true
			}
		}
		return nil, false

	case "csv":
		r := csv.NewReader(strings.NewReader(strings.TrimSpace(code)))
		records, err := r.ReadAll()
		if err != nil || len(records) < 1 {
			return nil, false
		}
		headers := records[0]
		rows := make([]map[string]string, 0, len(records)-1)
		for _, rec := range records[1:] {
			row := make(map[string]string, len(headers))
			for i, h := range headers {
				if i < len(rec) {
					row[h] = rec[i]
				}
			}
			rows = append(rows, row)
		}
		out, _ := json.MarshalIndent(rows, "", "  ")
		return &CodeResult{
			SandboxID: "native-csv",
			Language:  "csv",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true

	case "ini":
		parsed := make(map[string]any)
		section := ""
		for _, rawLine := range strings.Split(code, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.TrimSpace(line[1 : len(line)-1])
				if _, ok := parsed[section]; !ok {
					parsed[section] = make(map[string]string)
				}
				continue
			}
			if idx := strings.IndexByte(line, '='); idx > 0 {
				k := strings.TrimSpace(line[:idx])
				v := strings.TrimSpace(line[idx+1:])
				if section == "" {
					parsed[k] = v
				} else {
					parsed[section].(map[string]string)[k] = v
				}
			}
		}
		out, _ := json.MarshalIndent(parsed, "", "  ")
		return &CodeResult{
			SandboxID: "native-ini",
			Language:  "ini",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true

	case "crypto":
		trimmed := strings.TrimSpace(code)
		if strings.Contains(trimmed, "\n") {
			return nil, false
		}
		h256 := sha256.Sum256([]byte(trimmed))
		h512 := sha512.Sum512([]byte(trimmed))
		hmd5 := md5.Sum([]byte(trimmed))
		b64 := base64.StdEncoding.EncodeToString([]byte(trimmed))
		var buf bytes.Buffer
		fmt.Fprintf(&buf, "sha256: %s\nsha512: %s\nmd5: %s\nbase64: %s\n",
			hex.EncodeToString(h256[:]),
			hex.EncodeToString(h512[:]),
			hex.EncodeToString(hmd5[:]),
			b64,
		)
		return &CodeResult{
			SandboxID: "native-crypto",
			Language:  "crypto",
			ExitCode:  0,
			Stdout:    buf.String(),
			Duration:  time.Since(start),
		}, true

	case "markdown":
		var out strings.Builder
		for _, rawLine := range strings.Split(strings.TrimSpace(code), "\n") {
			line := strings.TrimSpace(rawLine)
			switch {
			case strings.HasPrefix(line, "### "):
				out.WriteString("<h3>" + line[4:] + "</h3>\n")
			case strings.HasPrefix(line, "## "):
				out.WriteString("<h2>" + line[3:] + "</h2>\n")
			case strings.HasPrefix(line, "# "):
				out.WriteString("<h1>" + line[2:] + "</h1>\n")
			case line != "":
				out.WriteString("<p>" + line + "</p>\n")
			}
		}
		return &CodeResult{
			SandboxID: "native-markdown",
			Language:  "markdown",
			ExitCode:  0,
			Stdout:    out.String(),
			Duration:  time.Since(start),
		}, true

	case "html":
		reScript := regexp.MustCompile(`(?is)<script[^>]*>.*?</script>|<style[^>]*>.*?</style>`)
		cleaned := reScript.ReplaceAllString(code, "")
		reOnAttr := regexp.MustCompile(`(?i)\s+on[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
		cleaned = reOnAttr.ReplaceAllString(cleaned, "")
		return &CodeResult{
			SandboxID: "native-html",
			Language:  "html",
			ExitCode:  0,
			Stdout:    cleaned + "\n",
			Duration:  time.Since(start),
		}, true

	case "regex":
		parts := strings.SplitN(code, "\n", 2)
		pat := strings.TrimSpace(parts[0])
		text := ""
		if len(parts) > 1 {
			text = parts[1]
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, false
		}
		matches := re.FindAllString(text, -1)
		if matches == nil {
			matches = []string{}
		}
		out, _ := json.Marshal(map[string]any{"count": len(matches), "matches": matches})
		return &CodeResult{
			SandboxID: "native-regex",
			Language:  "regex",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true

	case "diff":
		var adds, dels int
		for _, line := range strings.Split(code, "\n") {
			if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
				adds++
			} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
				dels++
			}
		}
		return &CodeResult{
			SandboxID: "native-diff",
			Language:  "diff",
			ExitCode:  0,
			Stdout:    fmt.Sprintf("additions=%d deletions=%d\n%s\n", adds, dels, strings.TrimSpace(code)),
			Duration:  time.Since(start),
		}, true

	case "xml":
		root, err := parseXMLNode(strings.NewReader(strings.TrimSpace(code)))
		if err != nil {
			return nil, false
		}
		out, _ := json.MarshalIndent(root, "", "  ")
		return &CodeResult{
			SandboxID: "native-xml",
			Language:  "xml",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true

	case "base64":
		trimmed := strings.TrimSpace(code)
		var out string
		if strings.HasPrefix(trimmed, "decode:") {
			dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(trimmed, "decode:")))
			if err != nil {
				return nil, false
			}
			out = string(dec) + "\n"
		} else {
			out = base64.StdEncoding.EncodeToString([]byte(trimmed)) + "\n"
		}
		return &CodeResult{
			SandboxID: "native-base64",
			Language:  "base64",
			ExitCode:  0,
			Stdout:    out,
			Duration:  time.Since(start),
		}, true

	case "url":
		u, err := url.Parse(strings.TrimSpace(code))
		if err != nil {
			return nil, false
		}
		out, _ := json.MarshalIndent(map[string]any{
			"scheme":   u.Scheme,
			"host":     u.Host,
			"path":     u.Path,
			"query":    u.Query(),
			"fragment": u.Fragment,
		}, "", "  ")
		return &CodeResult{
			SandboxID: "native-url",
			Language:  "url",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true

	case "jwt":
		parts := strings.Split(strings.TrimSpace(code), ".")
		if len(parts) < 2 {
			return nil, false
		}
		hdr, err1 := base64.RawURLEncoding.DecodeString(parts[0])
		pay, err2 := base64.RawURLEncoding.DecodeString(parts[1])
		if err1 != nil || err2 != nil {
			return nil, false
		}
		var hJSON, pJSON any
		if json.Unmarshal(hdr, &hJSON) != nil || json.Unmarshal(pay, &pJSON) != nil {
			return nil, false
		}
		out, _ := json.MarshalIndent(map[string]any{"header": hJSON, "payload": pJSON}, "", "  ")
		return &CodeResult{
			SandboxID: "native-jwt",
			Language:  "jwt",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true

	case "uuid":
		var b [16]byte
		_, _ = rand.Read(b[:])
		b[6] = (b[6] & 0x0f) | 0x40
		b[8] = (b[8] & 0x3f) | 0x80
		u := fmt.Sprintf("%08x-%04x-%04x-%04x-%012x\n", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
		return &CodeResult{
			SandboxID: "native-uuid",
			Language:  "uuid",
			ExitCode:  0,
			Stdout:    u,
			Duration:  time.Since(start),
		}, true

	case "yaml":
		parsed := make(map[string]any)
		for _, rawLine := range strings.Split(code, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			idx := strings.IndexByte(line, ':')
			if idx <= 0 {
				return nil, false
			}
			k := strings.TrimSpace(line[:idx])
			v := strings.TrimSpace(line[idx+1:])
			v = strings.Trim(v, `"'`)
			parsed[k] = v
		}
		out, _ := json.MarshalIndent(parsed, "", "  ")
		return &CodeResult{
			SandboxID: "native-yaml",
			Language:  "yaml",
			ExitCode:  0,
			Stdout:    string(out) + "\n",
			Duration:  time.Since(start),
		}, true
	}
	return nil, false
}

type xmlNode struct {
	Tag      string            `json:"tag"`
	Attrs    map[string]string `json:"attrs,omitempty"`
	Text     string            `json:"text,omitempty"`
	Children []*xmlNode        `json:"children,omitempty"`
}

func parseXMLNode(r io.Reader) (*xmlNode, error) {
	dec := xml.NewDecoder(r)
	var stack []*xmlNode
	var root *xmlNode
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xmlNode{Tag: t.Name.Local}
			if len(t.Attr) > 0 {
				n.Attrs = make(map[string]string, len(t.Attr))
				for _, a := range t.Attr {
					n.Attrs[a.Name.Local] = a.Value
				}
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.CharData:
			if len(stack) > 0 {
				txt := strings.TrimSpace(string(t))
				if txt != "" {
					stack[len(stack)-1].Text += txt
				}
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("empty xml")
	}
	return root, nil
}

// mathParser is a fast recursive-descent evaluator for single-line arithmetic expressions.
type mathParser struct {
	s   string
	pos int
}

func evalMathExpr(expr string) (float64, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" || strings.ContainsAny(expr, "\n;=") {
		return 0, fmt.Errorf("complex expression")
	}
	p := &mathParser{s: expr}
	val, err := p.parseAddSub()
	if err != nil {
		return 0, err
	}
	p.skipWS()
	if p.pos < len(p.s) {
		return 0, fmt.Errorf("unexpected char at %d", p.pos)
	}
	return val, nil
}

func (p *mathParser) skipWS() {
	for p.pos < len(p.s) && unicode.IsSpace(rune(p.s[p.pos])) {
		p.pos++
	}
}

func (p *mathParser) parseAddSub() (float64, error) {
	left, err := p.parseMulDiv()
	if err != nil {
		return 0, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.s) {
			return left, nil
		}
		op := p.s[p.pos]
		if op != '+' && op != '-' {
			return left, nil
		}
		p.pos++
		right, err := p.parseMulDiv()
		if err != nil {
			return 0, err
		}
		if op == '+' {
			left += right
		} else {
			left -= right
		}
	}
}

func (p *mathParser) parseMulDiv() (float64, error) {
	left, err := p.parsePow()
	if err != nil {
		return 0, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.s) {
			return left, nil
		}
		op := p.s[p.pos]
		if op != '*' && op != '/' && op != '%' {
			return left, nil
		}
		p.pos++
		right, err := p.parsePow()
		if err != nil {
			return 0, err
		}
		switch op {
		case '*':
			left *= right
		case '/':
			if right == 0 {
				return 0, fmt.Errorf("division by zero")
			}
			left /= right
		case '%':
			left = math.Mod(left, right)
		}
	}
}

func (p *mathParser) parsePow() (float64, error) {
	base, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	p.skipWS()
	if p.pos < len(p.s) && p.s[p.pos] == '^' {
		p.pos++
		exp, err := p.parsePow()
		if err != nil {
			return 0, err
		}
		return math.Pow(base, exp), nil
	}
	if p.pos+1 < len(p.s) && p.s[p.pos] == '*' && p.s[p.pos+1] == '*' {
		p.pos += 2
		exp, err := p.parsePow()
		if err != nil {
			return 0, err
		}
		return math.Pow(base, exp), nil
	}
	return base, nil
}

func (p *mathParser) parseUnary() (float64, error) {
	p.skipWS()
	if p.pos < len(p.s) && p.s[p.pos] == '-' {
		p.pos++
		v, err := p.parseUnary()
		return -v, err
	}
	if p.pos < len(p.s) && p.s[p.pos] == '+' {
		p.pos++
		return p.parseUnary()
	}
	return p.parsePrimary()
}

func (p *mathParser) parsePrimary() (float64, error) {
	p.skipWS()
	if p.pos >= len(p.s) {
		return 0, fmt.Errorf("unexpected end")
	}
	if p.s[p.pos] == '(' {
		p.pos++
		v, err := p.parseAddSub()
		if err != nil {
			return 0, err
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			return 0, fmt.Errorf("missing ')'")
		}
		p.pos++
		return v, nil
	}
	if unicode.IsLetter(rune(p.s[p.pos])) {
		start := p.pos
		for p.pos < len(p.s) && (unicode.IsLetter(rune(p.s[p.pos])) || unicode.IsDigit(rune(p.s[p.pos]))) {
			p.pos++
		}
		ident := strings.ToLower(p.s[start:p.pos])
		switch ident {
		case "pi":
			return math.Pi, nil
		case "e":
			return math.E, nil
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != '(' {
			return 0, fmt.Errorf("unknown identifier %q", ident)
		}
		p.pos++
		arg, err := p.parseAddSub()
		if err != nil {
			return 0, err
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			return 0, fmt.Errorf("missing ')'")
		}
		p.pos++
		switch ident {
		case "sqrt":
			return math.Sqrt(arg), nil
		case "abs":
			return math.Abs(arg), nil
		case "sin":
			return math.Sin(arg), nil
		case "cos":
			return math.Cos(arg), nil
		case "tan":
			return math.Tan(arg), nil
		case "log":
			return math.Log(arg), nil
		case "exp":
			return math.Exp(arg), nil
		case "floor":
			return math.Floor(arg), nil
		case "ceil":
			return math.Ceil(arg), nil
		default:
			return 0, fmt.Errorf("unknown func %q", ident)
		}
	}
	start := p.pos
	for p.pos < len(p.s) && (unicode.IsDigit(rune(p.s[p.pos])) || p.s[p.pos] == '.') {
		p.pos++
	}
	if start == p.pos {
		return 0, fmt.Errorf("expected number")
	}
	return strconv.ParseFloat(p.s[start:p.pos], 64)
}
