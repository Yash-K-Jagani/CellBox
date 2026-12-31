package snapshot

import (
	"bytes"
	"testing"
)

func TestDedupStoreIncremental(t *testing.T) {
	ds := NewDedupStore(16)
	v1 := []byte("0123456789abcdefAAAABBBBCCCCDDDD")
	m1, added1 := ds.Put(v1)
	if len(m1) != 2 || added1 != len(v1) {
		t.Fatalf("expected 2 new chunks (%d bytes), got %d (%d)", len(v1), len(m1), added1)
	}

	// Change only second chunk; first chunk must be deduplicated
	v2 := []byte("0123456789abcdefXXXXYYYYZZZZWWWW")
	m2, added2 := ds.Put(v2)
	if len(m2) != 2 || added2 != 16 {
		t.Fatalf("expected only 16 new bytes on incremental Put, got %d", added2)
	}

	got, err := ds.Get(m2)
	if err != nil || !bytes.Equal(got, v2) {
		t.Fatalf("reconstructed mismatch: err=%v got=%q", err, got)
	}
}
