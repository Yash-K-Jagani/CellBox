package osbox

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDefaultSeccompProfile(t *testing.T) {
	raw, err := DefaultSeccompJSON()
	if err != nil {
		t.Fatalf("DefaultSeccompJSON failed: %v", err)
	}
	var prof SeccompProfile
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if prof.DefaultAction != "SCMP_ACT_ALLOW" || len(prof.Syscalls) != 1 {
		t.Fatalf("unexpected profile: %+v", prof)
	}
	joined := strings.Join(prof.Syscalls[0].Names, ",")
	for _, want := range []string{"ptrace", "mount", "kexec_load", "reboot", "bpf"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected denied syscall %q in profile", want)
		}
	}
}
