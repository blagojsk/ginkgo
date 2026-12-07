package store

import (
	"context"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/testdb"
)

// TestEveryLookupCanFail: WhoAmI looks up memberships in several steps. With
// a cache that always misses, as when an entry expires mid-call, each step
// goes to the database, and a failure in any of them reaches the caller.
func TestEveryLookupCanFail(t *testing.T) {
	s, ctx := New(testdb.Pool(t)), context.Background()
	_, err := s.CreateOrg(ctx, "acme", "")
	testdb.Must(t, err)
	u, err := s.CreateUser(ctx, "ana", "")
	testdb.Must(t, err)
	testdb.Must(t, s.SetOrgMember(ctx, "acme", "ana", "owner"))
	var elapsed time.Duration
	s.cache.now = func() time.Time { elapsed += MembershipTTL; return time.Now().Add(elapsed) }
	p := &Principal{UserID: u.ID}
	n := testdb.Sweep(t, func(ctx context.Context) error { _, err := s.WhoAmI(ctx, p, "~/notes"); return err })
	if n != 4 {
		t.Errorf("WhoAmI made %d lookups, want 4: Me, the workspace, the layers and the org layer", n)
	}
}

// TestCacheDropsAStaleLookup: a membership read before an eviction, and put
// after it, would bring back what the eviction dropped, so it is not cached.
func TestCacheDropsAStaleLookup(t *testing.T) {
	s := New(nil)
	fresh := func() *membership { return &membership{expires: time.Now().Add(time.Minute)} }
	for name, invalidate := range map[string]func(){
		"evict": func() { s.cache.evict("ana") },
		"all":   s.InvalidateAccess,
	} {
		_, gen := s.cache.get("ana") // a lookup starts...
		invalidate()                 // ...an announcement lands...
		s.cache.put("ana", fresh(), gen)
		if mb, _ := s.cache.get("ana"); mb != nil {
			t.Errorf("%s: a lookup older than the invalidation was cached", name)
		}
	}
	_, gen := s.cache.get("ana")
	s.cache.put("ana", fresh(), gen)
	if mb, _ := s.cache.get("ana"); mb == nil {
		t.Error("an up-to-date lookup was not cached")
	}
}
