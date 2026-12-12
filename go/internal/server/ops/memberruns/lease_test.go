package memberruns

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestOnlyTheClaimantCanRenewOrConnectBeforeTheLeaseExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lease := NewLease("run", "one", "slot", "recipe")
		claim := lease.Claim()
		if len(claim.Lease) != 32 || claim.LeaseSecs != 60 || claim.ID != "run" {
			t.Fatalf("claim %+v", claim)
		}
		if lease.Connect("two", claim.Lease) || !lease.Connect("one", claim.Lease) || lease.Connect("one", claim.Lease) {
			t.Fatal("only the claimant connects, once")
		}
		time.Sleep(59 * time.Second)
		if lease.Renew("two", claim.Lease) || lease.Renew("one", "other") || !lease.Renew("one", claim.Lease) {
			t.Fatal("only the claimant renews")
		}
		time.Sleep(59 * time.Second)
		if !lease.Admitted("one", claim.Lease) {
			t.Fatal("the renewed lease expired")
		}
		start := time.Now()
		<-lease.Expired()
		if waited := time.Since(start); waited != time.Second {
			t.Fatalf("the lease expired %v after the last check", waited)
		}
		if lease.Admitted("one", claim.Lease) || lease.Renew("one", claim.Lease) {
			t.Fatal("the expired lease is still held")
		}
		if lease.Socket() != nil {
			t.Fatal("an expired lease handed a socket")
		}
	})
}
