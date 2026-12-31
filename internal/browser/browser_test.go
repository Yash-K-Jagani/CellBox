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
		http.SetCookie(w, &http.Cookie{Name: "cb_session", Value: "abc123", Path: "/"})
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

	ck, err := ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "cookies"})
	if err != nil || ck.Cookies["cb_session"] != "abc123" {
		t.Fatalf("expected persisted cookie cb_session=abc123, got %+v err=%v", ck, err)
	}

	desk, err := ctrl.DesktopAction(ctx, "sb-1", DesktopRequest{Action: "mouse_click", X: 320, Y: 240, Button: "left"})
	if err != nil || !desk.OK || !strings.Contains(desk.Output, "x=320 y=240") {
		t.Fatalf("DesktopAction failed: err=%v res=%+v", err, desk)
	}

	_, _ = ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "localstorage_set", Selector: "theme", Text: "dark"})
	lsGet, err := ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "localstorage_get", Selector: "theme"})
	if err != nil || lsGet.Output != "dark" {
		t.Fatalf("localstorage_get failed: err=%v res=%+v", err, lsGet)
	}
	evRes, err := ctrl.Execute(ctx, "sb-1", ActionRequest{Action: "eval_js", Script: "return document.title"})
	if err != nil || !evRes.OK || evRes.Output != "CellBox Test Page" {
		t.Fatalf("eval_js failed: err=%v res=%+v", err, evRes)
	}
}
