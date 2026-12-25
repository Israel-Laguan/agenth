Add an LRU cache

In cache.go, in package main like main.go, add a type Cache with NewCache(capacity int) *Cache, Put(key string, value int) and Get(key string) (int, bool). When a Put would hold more than capacity keys, drop the least recently used one. capacity is at least 1. Both a Get that finds the key and a Put count as a use. Use only the standard library.

Done when:
- The cache never holds more than capacity keys.
- Get and Put both mark the key as most recently used, also when Put replaces a value.
- cache_test.go covers eviction order and go test passes.
