package main

import (
	"testing"
	"time"
)

func TestCacheSetGetDelete(t *testing.T) {
	c := NewTTLCache(time.Minute)
	if _, ok := c.Get("missing"); ok {
		t.Error("Get on missing key reported hit")
	}
	c.Set("k", 42)
	v, ok := c.Get("k")
	if !ok || v.(int) != 42 {
		t.Errorf("Get(k) = %v, %v; want 42, true", v, ok)
	}
	c.Delete("k")
	if _, ok := c.Get("k"); ok {
		t.Error("Get after Delete reported hit")
	}
	c.Delete("never-set") // must not panic
}

func TestCacheTTLExpiry(t *testing.T) {
	c := NewTTLCache(40 * time.Millisecond)
	c.Set("k", "v1")
	if _, ok := c.Get("k"); !ok {
		t.Fatal("entry missing before TTL elapsed")
	}
	time.Sleep(80 * time.Millisecond)
	if v, ok := c.Get("k"); ok {
		t.Errorf("Get after expiry = %v, want miss", v)
	}
}

func TestCacheOverwriteRefreshesTTL(t *testing.T) {
	c := NewTTLCache(60 * time.Millisecond)
	c.Set("k", "v1")
	time.Sleep(35 * time.Millisecond)
	c.Set("k", "v2")                  // refresh: now expires ~60ms from here, not from first Set
	time.Sleep(40 * time.Millisecond) // 75ms total > original TTL, but < refreshed TTL
	v, ok := c.Get("k")
	if !ok {
		t.Fatal("entry expired although it was refreshed by overwrite")
	}
	if v.(string) != "v2" {
		t.Errorf("Get = %v, want v2", v)
	}
}

func TestCacheConcurrentAccess(t *testing.T) {
	c := NewTTLCache(time.Minute)
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 200; j++ {
				k := string(rune('a' + i%4))
				c.Set(k, j)
				c.Get(k)
				if i == 3 && j == 199 {
					c.Delete(k)
				}
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
