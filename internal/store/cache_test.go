package store

import (
	"testing"
	"time"
)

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
