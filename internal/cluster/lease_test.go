package cluster

import (
	"testing"
	"time"
)

func TestLeaderLeaseElection(t *testing.T) {
	lease := NewLeaderLease(10 * time.Second)
	t0 := time.Now()

	if !lease.TryAcquire("cp-1", t0) {
		t.Fatalf("expected cp-1 to acquire lease")
	}
	if lease.TryAcquire("cp-2", t0.Add(2*time.Second)) {
		t.Fatalf("expected cp-2 to be blocked while cp-1 holds lease")
	}
	if !lease.TryAcquire("cp-2", t0.Add(11*time.Second)) {
		t.Fatalf("expected cp-2 to take over after expiry")
	}
	if lease.Holder(t0.Add(12*time.Second)) != "cp-2" {
		t.Fatalf("expected holder cp-2")
	}
}
