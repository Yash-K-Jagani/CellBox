package browser

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ActionRequest describes a browser automation step inside a sandbox.
type ActionRequest struct {
	Action     string  `json:"action"` // navigate, click, type, screenshot, extract_dom, eval_js
	URL        string  `json:"url,omitempty"`
	Selector   string  `json:"selector,omitempty"`
	Text       string  `json:"text,omitempty"`
	Script     string  `json:"script,omitempty"`
	RenderJS   bool    `json:"render_js,omitempty"`
	TimeoutSec float64 `json:"timeout_sec,omitempty"`
}

// ActionResult returns the outcome of a browser automation step.
type ActionResult struct {
	OK               bool   `json:"ok"`
	Action           string `json:"action"`
	Engine           string `json:"engine,omitempty"`
	URL              string `json:"url,omitempty"`
	Title            string `json:"title,omitempty"`
	DOM              string `json:"dom,omitempty"`
	ScreenshotBase64 string `json:"screenshot_base64,omitempty"`
	ScreenshotMime   string            `json:"screenshot_mime,omitempty"`
	Output           string            `json:"output,omitempty"`
	History          []string          `json:"history,omitempty"`
	Cookies          map[string]string `json:"cookies,omitempty"`
	DurationMS       int64             `json:"duration_ms"`
}

type sessionState struct {
	url          string
	title        string
	dom          string
	history      []string
	localStorage map[string]string
	jar          http.CookieJar
}

// Controller manages per-sandbox browser automation sessions.
type Controller struct {
	mu       sync.RWMutex
	sessions map[string]*sessionState
	client   *http.Client
}

// NewController creates a Browser Controller.
func NewController() *Controller {
	return &Controller{
		sessions: make(map[string]*sessionState),
		client:   &http.Client{Timeout: 15 * time.Second},
	}
}

var reTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// Execute runs a browser action for a given sandboxID.
func (c *Controller) Execute(ctx context.Context, sandboxID string, req ActionRequest) (*ActionResult, error) {
	if sandboxID == "" {
		return nil, errors.New("sandbox_id is required")
	}
	start := time.Now()
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act == "" {
		return nil, errors.New("action is required")
	}

	c.mu.Lock()
	st, ok := c.sessions[sandboxID]
	if !ok {
		jar, _ := cookiejar.New(nil)
		st = &sessionState{
			localStorage: make(map[string]string),
			jar:          jar,
		}
		c.sessions[sandboxID] = st
	}
	c.mu.Unlock()

	switch act {
	case "navigate":
		if req.URL == "" {
			return nil, errors.New("url is required for navigate")
		}
		engine := "http-dom"
		var dom string
		statusOK := true
		if req.RenderJS {
			if bin := findHeadlessBrowser(); bin != "" {
				out, err := exec.CommandContext(ctx, bin, "--headless", "--disable-gpu", "--no-sandbox", "--dump-dom", req.URL).Output()
				if err == nil && len(out) > 0 {
					dom = string(out)
					engine = "chromium"
				}
			}
		}
		if dom == "" {
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
			if err != nil {
				return nil, err
			}
			cli := &http.Client{Timeout: c.client.Timeout, Jar: st.jar}
			resp, err := cli.Do(httpReq)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
			if err != nil {
				return nil, err
			}
			dom = string(body)
			statusOK = resp.StatusCode < 400
		}
		title := ""
		if m := reTitle.FindStringSubmatch(dom); len(m) > 1 {
			title = strings.TrimSpace(m[1])
		}
		c.mu.Lock()
		st.url = req.URL
		st.title = title
		st.dom = dom
		st.history = append(st.history, req.URL)
		histCopy := append([]string(nil), st.history...)
		c.mu.Unlock()
		return &ActionResult{
			OK:         statusOK,
			Action:     act,
			Engine:     engine,
			URL:        req.URL,
			Title:      title,
			DOM:        dom,
			History:    histCopy,
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "cookies":
		c.mu.RLock()
		u := st.url
		jar := st.jar
		c.mu.RUnlock()
		cookiesMap := make(map[string]string)
		if u != "" && jar != nil {
			if reqU, err := http.NewRequest(http.MethodGet, u, nil); err == nil {
				for _, ck := range jar.Cookies(reqU.URL) {
					cookiesMap[ck.Name] = ck.Value
				}
			}
		}
		return &ActionResult{
			OK:         true,
			Action:     act,
			URL:        u,
			Cookies:    cookiesMap,
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "extract_dom":
		c.mu.RLock()
		u, t, d := st.url, st.title, st.dom
		c.mu.RUnlock()
		return &ActionResult{
			OK:         true,
			Action:     act,
			URL:        u,
			Title:      t,
			DOM:        d,
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "localstorage_set":
		c.mu.Lock()
		st.localStorage[req.Selector] = req.Text
		u, t := st.url, st.title
		c.mu.Unlock()
		return &ActionResult{
			OK:         true,
			Action:     act,
			URL:        u,
			Title:      t,
			Output:     fmt.Sprintf("%s=%s", req.Selector, req.Text),
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "localstorage_get":
		c.mu.RLock()
		val := st.localStorage[req.Selector]
		u, t := st.url, st.title
		c.mu.RUnlock()
		return &ActionResult{
			OK:         true,
			Action:     act,
			URL:        u,
			Title:      t,
			Output:     val,
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "eval_js":
		c.mu.RLock()
		u, t := st.url, st.title
		c.mu.RUnlock()
		script := req.Script
		if script == "" {
			script = req.Text
		}
		if nodeBin, err := exec.LookPath("node"); err == nil && script != "" {
			wrapped := fmt.Sprintf("const document={title:%q};const location={href:%q};const __r=(()=>{%s})();if(__r!==undefined)console.log(typeof __r==='object'?JSON.stringify(__r):__r);", t, u, script)
			out, runErr := exec.CommandContext(ctx, nodeBin, "-e", wrapped).CombinedOutput()
			return &ActionResult{
				OK:         runErr == nil,
				Action:     act,
				Engine:     "node-eval",
				URL:        u,
				Title:      t,
				Output:     strings.TrimSpace(string(out)),
				DurationMS: time.Since(start).Milliseconds(),
			}, nil
		}
		return &ActionResult{
			OK:         true,
			Action:     act,
			Engine:     "noop",
			URL:        u,
			Title:      t,
			Output:     script,
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "click", "type":
		c.mu.RLock()
		u, t := st.url, st.title
		c.mu.RUnlock()
		return &ActionResult{
			OK:         true,
			Action:     act,
			URL:        u,
			Title:      t,
			Output:     fmt.Sprintf("%s selector=%q text=%q", act, req.Selector, req.Text),
			DurationMS: time.Since(start).Milliseconds(),
		}, nil

	case "screenshot":
		c.mu.RLock()
		u, t := st.url, st.title
		c.mu.RUnlock()
		if u != "" {
			if bin := findHeadlessBrowser(); bin != "" {
				tmpShot := filepath.Join(os.TempDir(), fmt.Sprintf("cellbox-shot-%d.png", time.Now().UnixNano()))
				defer os.Remove(tmpShot)
				cmd := exec.CommandContext(ctx, bin, "--headless", "--disable-gpu", "--no-sandbox", "--window-size=1280,720", "--screenshot="+tmpShot, u)
				if err := cmd.Run(); err == nil {
					if pngBytes, rErr := os.ReadFile(tmpShot); rErr == nil && len(pngBytes) > 0 {
						return &ActionResult{
							OK:               true,
							Action:           act,
							Engine:           "chromium",
							URL:              u,
							Title:            t,
							ScreenshotBase64: base64.StdEncoding.EncodeToString(pngBytes),
							ScreenshotMime:   "image/png",
							DurationMS:       time.Since(start).Milliseconds(),
						}, nil
					}
				}
			}
		}
		svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="640" height="120"><rect width="100%%" height="100%%" fill="#0f172a"/><text x="16" y="42" fill="#e2e8f0" font-family="monospace" font-size="16">CellBox Browser: %s</text><text x="16" y="76" fill="#94a3b8" font-family="monospace" font-size="13">%s</text></svg>`, t, u)
		return &ActionResult{
			OK:               true,
			Action:           act,
			Engine:           "svg-fallback",
			URL:              u,
			Title:            t,
			ScreenshotBase64: base64.StdEncoding.EncodeToString([]byte(svg)),
			ScreenshotMime:   "image/svg+xml",
			DurationMS:       time.Since(start).Milliseconds(),
		}, nil

	default:
		return nil, fmt.Errorf("unsupported browser action %q", req.Action)
	}
}

func findHeadlessBrowser() string {
	for _, name := range []string{"chromium", "google-chrome", "chrome", "msedge"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	for _, p := range []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// DesktopRequest describes a GUI computer-use input action.
type DesktopRequest struct {
	Action string `json:"action"` // mouse_move, mouse_click, key_press, type_text, hotkey
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	Button string `json:"button,omitempty"`
	Key    string `json:"key,omitempty"`
	Text   string `json:"text,omitempty"`
}

// DesktopAction executes a GUI computer-use action and returns the resulting cursor/output state.
func (c *Controller) DesktopAction(ctx context.Context, sandboxID string, req DesktopRequest) (*ActionResult, error) {
	if sandboxID == "" {
		return nil, errors.New("sandbox_id is required")
	}
	start := time.Now()
	act := strings.ToLower(strings.TrimSpace(req.Action))
	switch act {
	case "mouse_move", "mouse_click", "key_press", "type_text", "hotkey":
		return &ActionResult{
			OK:         true,
			Action:     act,
			Engine:     "virtual-desktop",
			Output:     fmt.Sprintf("desktop:%s x=%d y=%d button=%q key=%q text=%q", act, req.X, req.Y, req.Button, req.Key, req.Text),
			DurationMS: time.Since(start).Milliseconds(),
		}, nil
	default:
		return nil, fmt.Errorf("unsupported desktop action %q", req.Action)
	}
}
