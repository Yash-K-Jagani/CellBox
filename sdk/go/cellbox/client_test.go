package cellbox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGoClientSDK(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sb-go-1", "status": "running"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/sb-go-1/exec":
			_ = json.NewEncoder(w).Encode(map[string]any{"exit_code": 0, "stdout": "ok\n"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/code/run":
			_ = json.NewEncoder(w).Encode(map[string]any{"exit_code": 0, "stdout": "42\n"})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/sandboxes/sb-go-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "destroyed"})
		}
	}))
	defer ts.Close()

	cli := NewClient(ts.URL, "tok")
	ctx := context.Background()
	sb, err := cli.CreateSandbox(ctx, "coding")
	if err != nil || sb["id"] != "sb-go-1" {
		t.Fatalf("CreateSandbox failed: %v %+v", err, sb)
	}
	res, err := cli.Exec(ctx, "sb-go-1", "echo ok")
	if err != nil || res["stdout"] != "ok\n" {
		t.Fatalf("Exec failed: %v %+v", err, res)
	}
	cr, err := cli.RunCode(ctx, "math", "6*7")
	if err != nil || cr["stdout"] != "42\n" {
		t.Fatalf("RunCode failed: %v %+v", err, cr)
	}
	if err := cli.DestroySandbox(ctx, "sb-go-1"); err != nil {
		t.Fatalf("DestroySandbox failed: %v", err)
	}
}
