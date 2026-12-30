package vault

import "testing"

func TestVaultLifecycleAndScrubbing(t *testing.T) {
	v := NewStore()
	if err := v.Set("OPENAI_KEY", "sk-secret-12345", []string{"api.openai.com"}); err != nil {
		t.Fatalf("Set failed: %v", err)
	}

	val, err := v.Get("OPENAI_KEY")
	if err != nil || val != "sk-secret-12345" {
		t.Fatalf("Get failed: %v %q", err, val)
	}

	list := v.List()
	if len(list) != 1 || list[0].Name != "OPENAI_KEY" {
		t.Fatalf("List unexpected: %+v", list)
	}

	scrubbed := v.Scrub("using key sk-secret-12345 now")
	if scrubbed != "using key [REDACTED:OPENAI_KEY] now" {
		t.Fatalf("Scrub failed: %q", scrubbed)
	}

	if err := v.Delete("OPENAI_KEY"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := v.Get("OPENAI_KEY"); err != ErrSecretNotFound {
		t.Fatalf("expected ErrSecretNotFound, got %v", err)
	}
}
