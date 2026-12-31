package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBrowserController(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><head><title>CellBox Test Page</title></head><body><h1>Hello</h1></body></html>"))
	}))
	defer ts.Close()

	ctrl := NewController()
	ctx := context.Background()

	nav, err := ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "navigate", URL: ts.URL})
	if err != nil || !nav.OK || nav.Title != "CellBox Test Page" {
		t.Fatalf("navigate failed: err=%v res=%+v", err, nav)
	}

	dom, err := ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "extract_dom"})
	if err != nil || !strings.Contains(dom.DOM, "<h1>Hello</h1>") {
		t.Fatalf("extract_dom failed: err=%v res=%+v", err, dom)
	}

	shot, err := ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "screenshot"})
	if err != nil || shot.ScreenshotBase64 == "" || shot.ScreenshotMime == "" {
		t.Fatalf("screenshot failed: err=%v res=%+v", err, shot)
	}
}
