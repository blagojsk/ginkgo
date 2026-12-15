package auth

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/store"
)

// TestCacheDropsAStaleLookup: a key read before a revocation is announced,
// and put after it, would keep the revoked key working, so it is not cached.
func TestCacheDropsAStaleLookup(t *testing.T) {
	a := New(nil)
	h := Hash("gk_x")
	p := &store.Principal{KeyID: "k1"}
	c := cached{p: p, use: asBearer, expires: time.Now().Add(time.Minute)}
	for name, invalidate := range map[string]func(){
		"revoked": func() { a.Invalidate("key:k1") },
		"all":     a.InvalidateAll,
		"token":   func() { a.Invalidate("token:" + hex.EncodeToString(h[:])) },
	} {
		_, gen := a.lookup(h) // a lookup starts...
		invalidate()          // ...an announcement lands...
		a.put(h, c, gen)
		if got, _ := a.lookup(h); got != nil {
			t.Errorf("%s: a lookup older than the invalidation was cached", name)
		}
	}
	_, gen := a.lookup(h)
	a.put(h, c, gen)
	if got, _ := a.lookup(h); got == nil || got.p != p {
		t.Error("an up-to-date lookup was not cached")
	}
	for _, junk := range []string{"token:zz", "token:abcd", "other"} {
		a.Invalidate(junk) // malformed announcements are ignored
	}
	if got, _ := a.lookup(h); got == nil {
		t.Error("a malformed announcement evicted a key")
	}
	a.Invalidate("token:" + hex.EncodeToString(h[:]))
	if got, _ := a.lookup(h); got != nil {
		t.Error("a withdrawn token stayed cached")
	}
}

// TestCacheIsBounded: a full cache starts over rather than growing.
func TestCacheIsBounded(t *testing.T) {
	a := New(nil)
	a.maxCached = 2
	for _, k := range []string{"gk_a", "gk_b", "gk_c"} {
		_, gen := a.lookup(Hash(k))
		a.put(Hash(k), cached{p: &store.Principal{KeyID: k}, expires: time.Now().Add(time.Minute)}, gen)
	}
	if len(a.cache) != 1 {
		t.Errorf("%d cached, want only the newest", len(a.cache))
	}
	if p, _ := a.lookup(Hash("gk_c")); p == nil {
		t.Error("the newest key is not cached")
	}
}
