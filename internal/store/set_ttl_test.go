package store

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"
)

func setOf(members ...string) *SetValue {
	v := &SetValue{}
	v.Lock()
	if len(members) > 0 {
		v.PrepareAdd(members[0], len(members))
	}
	for _, m := range members {
		v.AddMember(m)
	}
	v.Unlock()
	return v
}

func setOrder(v *SetValue) string {
	var out []string
	v.Range(func(m string) bool {
		out = append(out, m)
		return true
	})
	return fmt.Sprint(out)
}

// The listpackex orders are Redis 8.12.0's (SMEMBERS after the same
// commands): members by expiry, the most recently given one first among
// equal expiries, then the members without one in the order they got there.
func TestSetMemberTTLListpackExOrder(t *testing.T) {
	v := setOf("a", "b", "c")
	v.Lock()
	defer v.Unlock()
	if v.Encoding() != "listpack" || v.HasExpireSupport() {
		t.Fatalf("encoding %q", v.Encoding())
	}
	// SPEXPIRE s 100000 MEMBERS 1 b
	v.ConvertToExpireEncoding()
	v.SetMemberExpire("b", 5000)
	if v.Encoding() != "listpackex" || setOrder(v) != "[b a c]" {
		t.Fatalf("%s %s", v.Encoding(), setOrder(v))
	}
	// SPERSIST s MEMBERS 1 b: the member goes to the end, and the set
	// stays a listpackex.
	v.SetMemberExpire("b", 0)
	if v.Encoding() != "listpackex" || setOrder(v) != "[a c b]" || v.NextMemberExpiry() != 0 {
		t.Fatalf("%s %s %d", v.Encoding(), setOrder(v), v.NextMemberExpiry())
	}
	// SPEXPIREAT s T MEMBERS 2 c a: equal expiries, the later one first.
	v.SetMemberExpire("c", 7000)
	v.SetMemberExpire("a", 7000)
	if setOrder(v) != "[a c b]" {
		t.Fatalf("ties: %s", setOrder(v))
	}
	v.SetMemberExpire("b", 6000)
	if setOrder(v) != "[b a c]" || v.NextMemberExpiry() != 6000 {
		t.Fatalf("%s %d", setOrder(v), v.NextMemberExpiry())
	}
	// The same expiry again does not move the member.
	v.SetMemberExpire("c", 7000)
	if setOrder(v) != "[b a c]" {
		t.Fatalf("same expiry moved it: %s", setOrder(v))
	}
	// SADD appends a member without an expiry.
	v.AddMember("d")
	if setOrder(v) != "[b a c d]" {
		t.Fatalf("%s", setOrder(v))
	}
	// SEXPIRE i 100 MEMBERS 1 2 on an intset {1 2 3}: 2 1 3.
	i := setOf("3", "1", "2")
	i.Lock()
	defer i.Unlock()
	if i.Encoding() != "intset" {
		t.Fatal(i.Encoding())
	}
	i.ConvertToExpireEncoding()
	i.SetMemberExpire("2", 100)
	if i.Encoding() != "listpackex" || setOrder(i) != "[2 1 3]" {
		t.Fatalf("%s %s", i.Encoding(), setOrder(i))
	}
}

func TestSetMemberTTLConversions(t *testing.T) {
	members := make([]string, 129)
	for i := range members {
		members[i] = fmt.Sprint("m", i)
	}
	// A listpack too big for a listpackex becomes a hash table that holds
	// expiries.
	big := setOf(members...)
	big.Lock()
	if big.Encoding() != "hashtable" {
		t.Fatal(big.Encoding())
	}
	big.ConvertToExpireEncoding()
	if big.Encoding() != "hashtable" || !big.HasExpireSupport() {
		t.Fatal("a hash table gets the expiry metadata")
	}
	big.Unlock()

	// A listpackex that outgrows a listpack becomes a hash table and keeps
	// the expiries.
	v := setOf(members[:128]...)
	v.Lock()
	defer v.Unlock()
	v.ConvertToExpireEncoding()
	v.SetMemberExpire("m5", 9000)
	if v.Encoding() != "listpackex" {
		t.Fatal(v.Encoding())
	}
	v.AddMemberEx("new", 8000)
	if v.Encoding() != "hashtable" || !v.HasExpireSupport() || v.MemberExpireAt("m5") != 9000 || v.MemberExpireAt("new") != 8000 || v.NextMemberExpiry() != 8000 {
		t.Fatalf("%s %d %d", v.Encoding(), v.MemberExpireAt("m5"), v.MemberExpireAt("new"))
	}
	// A long member does too.
	w := setOf("a")
	w.Lock()
	defer w.Unlock()
	w.ConvertToExpireEncoding()
	w.AddMember(fmt.Sprintf("%070d", 1))
	if w.Encoding() != "hashtable" || !w.HasExpireSupport() {
		t.Fatal(w.Encoding())
	}
}

func TestSetMemberTTLLiveViewAndExpireDue(t *testing.T) {
	v := setOf("a", "b", "c", "d")
	v.Lock()
	defer v.Unlock()
	v.ConvertToExpireEncoding()
	v.SetMemberExpire("c", 100)
	v.SetMemberExpire("a", 200)
	v.SetMemberExpire("d", 300)
	// At 200, c is expired and a not yet: the expiry must be before now.
	if v.LiveCard(200) != 3 || v.HasLive("c", 200) || !v.HasLive("a", 200) || v.Card() != 4 {
		t.Fatalf("live %d", v.LiveCard(200))
	}
	var live []string
	v.RangeLive(250, func(m string) bool { live = append(live, m); return true })
	if fmt.Sprint(live) != "[d b]" {
		t.Fatalf("live %v", live)
	}
	// A clock of 0 (loading, the master's stream) expires nothing.
	if v.LiveCard(0) != 4 || !v.HasLive("c", 0) {
		t.Fatal("nothing expires at clock 0")
	}
	if got := v.ExpireDue(400, 2); fmt.Sprint(got) != "[c a]" {
		t.Fatalf("due %v", got)
	}
	if got := v.ExpireDue(400, 0); fmt.Sprint(got) != "[d]" || setOrder(v) != "[b]" || v.NextMemberExpiry() != 0 {
		t.Fatalf("due %v, left %s", got, setOrder(v))
	}

	// The same in a hash table.
	h := setOf("x" + string(make([]byte, 70)))
	h.Lock()
	h.ConvertToExpireEncoding()
	for i, m := range []string{"p", "q", "r"} {
		h.AddMemberEx(m, int64(300-100*i))
	}
	if h.Encoding() != "hashtable" || h.NextMemberExpiry() != 100 {
		t.Fatal(h.Encoding(), h.NextMemberExpiry())
	}
	if got := h.ExpireDue(250, 0); fmt.Sprint(got) != "[r q]" || h.Card() != 2 || h.NextMemberExpiry() != 300 {
		t.Fatalf("due %v card %d", got, h.Card())
	}
	recount := h.RecountSize()
	h.Unlock()
	if got := h.SizeOf(); got != recount {
		t.Fatalf("size %d, recount %d", got, recount)
	}
}

func TestSetMemberTTLMergeAndClone(t *testing.T) {
	// SUNIONSTORE keeps the farthest expiry, SINTERSTORE the nearest, and a
	// source member without one does not clear another's.
	u := NewIntsetSet()
	u.Lock()
	u.AddMergeExpire("1", 0, true)
	u.AddMergeExpire("1", 500, true)
	u.AddMergeExpire("1", 300, true)
	u.AddMergeExpire("2", 300, true)
	u.AddMergeExpire("2", 0, true)
	if u.Encoding() != "listpackex" || u.MemberExpireAt("1") != 500 || u.MemberExpireAt("2") != 300 || setOrder(u) != "[2 1]" {
		t.Fatalf("%s %s", u.Encoding(), setOrder(u))
	}
	u.Unlock()
	i := NewListpackSet()
	i.Lock()
	i.AddMergeExpire("a", 500, false)
	i.AddMergeExpire("a", 300, false)
	i.AddMergeExpire("a", 900, false)
	if i.MemberExpireAt("a") != 300 {
		t.Fatal(i.MemberExpireAt("a"))
	}
	i.Unlock()

	c := u.Clone().(*SetValue)
	c.Lock()
	defer c.Unlock()
	if c.Encoding() != "listpackex" || c.MemberExpireAt("1") != 500 || c.NextMemberExpiry() != 300 || setOrder(c) != "[2 1]" {
		t.Fatalf("clone %s %s", c.Encoding(), setOrder(c))
	}
	c.SetMemberExpire("1", 0)
	if u.MemberExpireAt("1") != 500 {
		t.Fatal("the clone shares the expiries")
	}
}

// memberExpiryRecorder captures OnSetMembersExpiredLocked calls.
type memberExpiryRecorder struct {
	mu      sync.Mutex
	members map[string][]string
}

func recordMemberExpiry(s *Store) *memberExpiryRecorder {
	r := &memberExpiryRecorder{members: make(map[string][]string)}
	s.SetHooks(StoreHooks{OnSetMembersExpiredLocked: func(_ *Store, key string, members []string) {
		r.mu.Lock()
		r.members[key] = append(r.members[key], members...)
		r.mu.Unlock()
	}})
	return r
}

func (r *memberExpiryRecorder) get(key string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.members[key]...)
	sort.Strings(out)
	return fmt.Sprint(out)
}

func setMemberTTL(t *testing.T, s *Store, key string, at int64, members ...string) {
	t.Helper()
	entry, ok := s.shards[s.shardIndex(key)].Get(key)
	if !ok {
		t.Fatalf("%s missing", key)
	}
	v := entry.Value().(*SetValue)
	v.Lock()
	v.ConvertToExpireEncoding()
	for _, m := range members {
		v.SetMemberExpire(m, at)
	}
	v.Unlock()
	s.ScheduleSetMemberExpiry(key, v)
	s.Reaccount(key)
}

func TestSetMemberLazyExpiry(t *testing.T) {
	s := NewStore()
	rec := recordMemberExpiry(s)
	if err := s.Set("s", setOf("a", "b", "c"), SetOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	setMemberTTL(t, s, "s", now-10, "a", "b")
	setMemberTTL(t, s, "s", now+time.Hour.Milliseconds(), "c")
	// A read does not remove them: SCARD still counts them, as in Redis.
	entry, _ := s.Get("s")
	v := entry.Value().(*SetValue)
	if v.Card() != 3 {
		t.Fatal("a read removed expired members")
	}
	before := GlobalMetrics.ExpiredSubkeys.Load()
	// One member looked up (SISMEMBER).
	if got, deleted := s.ReapSetMembers("s", []string{"a", "c", "zz"}, now); fmt.Sprint(got) != "[a]" || deleted {
		t.Fatalf("reaped %v %v", got, deleted)
	}
	if rec.get("s") != "[a]" || GlobalMetrics.ExpiredSubkeys.Load()-before != 1 {
		t.Fatalf("recorded %s", rec.get("s"))
	}
	checkMemUsage(t, s)
	// Nothing is removed while loading or on a replica.
	s.passiveExpiry.Store(true)
	if got, _ := s.ReapSetMembers("s", nil, now); got != nil {
		t.Fatal("a replica removed a member")
	}
	s.passiveExpiry.Store(false)
	// The sweep (SADD, SPOP...) removes the rest, then the key with the last.
	if got, _ := s.ReapSetMembers("s", nil, now); fmt.Sprint(got) != "[b]" {
		t.Fatalf("swept %v", got)
	}
	setMemberTTL(t, s, "s", now-5, "c")
	if got, deleted := s.ReapSetMembers("s", []string{"c"}, now); fmt.Sprint(got) != "[c]" || !deleted {
		t.Fatalf("last member %v %v", got, deleted)
	}
	if s.Exists("s") || s.KeyCount() != 0 || s.MemUsage() != 0 || !v.IsDead() {
		t.Fatal("the key goes with its last member")
	}
}

func TestSetMemberActiveExpiry(t *testing.T) {
	s := NewStore()
	rec := recordMemberExpiry(s)
	s.StartExpiry()
	defer s.StopExpiry()
	soon := time.Now().Add(50 * time.Millisecond).UnixMilli()
	for i := 0; i < 30; i++ {
		key := fmt.Sprint("s", i)
		if err := s.Set(key, setOf("gone", "kept"), SetOptions{}); err != nil {
			t.Fatal(err)
		}
		setMemberTTL(t, s, key, soon, "gone")
	}
	if err := s.Set("all", setOf("x", "y"), SetOptions{}); err != nil {
		t.Fatal(err)
	}
	setMemberTTL(t, s, "all", soon, "x", "y")
	if err := s.Set("later", setOf("x"), SetOptions{}); err != nil {
		t.Fatal(err)
	}
	setMemberTTL(t, s, "later", time.Now().Add(time.Hour).UnixMilli(), "x")
	if s.Subexpiry() != 32 {
		t.Fatalf("subexpiry %d", s.Subexpiry())
	}
	// The active cycle visits the keys in no set order: wait for all.
	done := func() bool {
		for i := 0; i < 30; i++ {
			if rec.get(fmt.Sprint("s", i)) != "[gone]" {
				return false
			}
		}
		return rec.get("all") == "[x y]" && s.KeyCount() == 31
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !done() {
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 30; i++ {
		if got := rec.get(fmt.Sprint("s", i)); got != "[gone]" {
			t.Fatalf("s%d: expired %v", i, got)
		}
	}
	if rec.get("all") != "[x y]" || s.KeyCount() != 31 {
		t.Fatalf("keys %d: the emptied set goes", s.KeyCount())
	}
	if s.HashFieldExpiryScheduled() != 1 || s.Subexpiry() != 1 {
		t.Fatalf("scheduled %d subexpiry %d, want only \"later\"", s.HashFieldExpiryScheduled(), s.Subexpiry())
	}
	checkMemUsage(t, s)
}
