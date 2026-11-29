package cache

import (
	"testing"
	"time"
)

func TestLRUEvictsAndExpires(t *testing.T) {
	now := time.Unix(0, 0)
	c := New(2, time.Minute, func() time.Time { return now })
	c.Put("a", []byte("1"))
	c.Put("b", []byte("2"))
	if _, ok := c.Get("a"); !ok { // a becomes most recently used
		t.Fatal("a missing")
	}
	c.Put("c", []byte("3")) // evicts b
	if _, ok := c.Get("b"); ok {
		t.Error("b should have been evicted")
	}
	c.Put("a", []byte("updated"))
	if v, _ := c.Get("a"); string(v) != "updated" || c.Len() != 2 {
		t.Errorf("a = %s, len = %d", v, c.Len())
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get("a"); ok {
		t.Error("entry should have expired")
	}
}
