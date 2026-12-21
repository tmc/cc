package resumetui

// previewCacheKey uniquely identifies a cached preview entry.
type previewCacheKey struct {
	path        string
	modUnixNano int64
	tab         PreviewTab
	query       string
}

type previewCacheEntry struct {
	key  previewCacheKey
	data PreviewData
}

// previewCache is a small fixed-capacity LRU cache (32 entries) for Tier-2
// preview panes. It is only accessed on the Bubble Tea Update goroutine.
type previewCache struct {
	cap     int
	entries []previewCacheEntry
}

func newPreviewCache(capacity int) *previewCache {
	if capacity <= 0 {
		capacity = 32
	}
	return &previewCache{
		cap:     capacity,
		entries: make([]previewCacheEntry, 0, capacity),
	}
}

func (c *previewCache) get(k previewCacheKey) (PreviewData, bool) {
	for i := range c.entries {
		if c.entries[i].key == k {
			// Move to front (MRU).
			e := c.entries[i]
			copy(c.entries[1:i+1], c.entries[0:i])
			c.entries[0] = e
			return e.data, true
		}
	}
	return PreviewData{}, false
}

func (c *previewCache) put(k previewCacheKey, d PreviewData) {
	for i := range c.entries {
		if c.entries[i].key == k {
			c.entries[i].data = d
			e := c.entries[i]
			copy(c.entries[1:i+1], c.entries[0:i])
			c.entries[0] = e
			return
		}
	}
	if len(c.entries) >= c.cap {
		c.entries = c.entries[:c.cap-1]
	}
	c.entries = append(c.entries, previewCacheEntry{})
	copy(c.entries[1:], c.entries[:len(c.entries)-1])
	c.entries[0] = previewCacheEntry{key: k, data: d}
}

func (c *previewCache) clear() {
	c.entries = c.entries[:0]
}
