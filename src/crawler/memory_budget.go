package crawler

import (
	"context"
	"runtime/debug"
	"sync"
	"time"
)

type assetMemoryBudget struct {
	maxBytes int64

	mu         sync.Mutex
	used       int64
	reserved   int64
	owner      *assetCaptureBudget
	cacheBytes int64
	changed    chan struct{}
	evict      func(int64) int64

	releaseGoLimit func()
}

func newAssetMemoryBudget(maxBytes int64) *assetMemoryBudget {
	if maxBytes <= 0 {
		return nil
	}
	return &assetMemoryBudget{
		maxBytes:       maxBytes,
		changed:        make(chan struct{}),
		releaseGoLimit: acquireGoMemoryLimit(maxBytes),
	}
}

func (budget *assetMemoryBudget) reserve(ctx context.Context, bytes, pageRetained int64, owner *assetCaptureBudget) bool {
	if budget == nil || bytes <= 0 {
		return true
	}
	if bytes > budget.maxBytes || pageRetained > budget.maxBytes-bytes {
		return false
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	requestedGC := false
	for {
		budget.mu.Lock()
		if ctx.Err() != nil {
			budget.mu.Unlock()
			return false
		}
		if budget.owner == nil && budget.reserved == 0 {
			budget.owner = owner
		}
		if budget.owner == owner && budget.used <= budget.maxBytes-bytes &&
			budget.reserved <= budget.maxBytes-budget.used-bytes {
			budget.reserved += bytes
			budget.mu.Unlock()
			return true
		}
		needed := bytes - (budget.maxBytes - budget.used - budget.reserved)
		changed := budget.changed
		budget.mu.Unlock()

		if needed > 0 && budget.evict != nil {
			budget.evict(needed)
		}
		if !requestedGC {
			debug.FreeOSMemory()
			requestedGC = true
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		case <-ticker.C:
		}
	}
}

func (budget *assetMemoryBudget) acquirePage(ctx context.Context, owner *assetCaptureBudget) bool {
	if budget == nil {
		return true
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		budget.mu.Lock()
		if ctx.Err() != nil {
			budget.mu.Unlock()
			return false
		}
		if budget.owner == nil && budget.reserved == 0 {
			budget.owner = owner
		}
		if budget.owner == owner {
			budget.mu.Unlock()
			return true
		}
		changed := budget.changed
		budget.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		case <-ticker.C:
		}
	}
}

func (budget *assetMemoryBudget) commit(reservation, retained int64) {
	if budget == nil {
		return
	}
	budget.mu.Lock()
	budget.reserved -= reservation
	budget.used += retained
	budget.notifyLocked()
	budget.mu.Unlock()
}

func (budget *assetMemoryBudget) release(bytes int64, owner *assetCaptureBudget) {
	budget.releasePage(bytes, 0, owner)
}

func (budget *assetMemoryBudget) releasePage(bytes, cachedBytes int64, owner *assetCaptureBudget) {
	if budget == nil {
		return
	}
	budget.mu.Lock()
	if budget.owner != owner {
		budget.mu.Unlock()
		return
	}
	if cachedBytes < 0 {
		cachedBytes = 0
	}
	if cachedBytes > bytes {
		cachedBytes = bytes
	}
	if released := bytes - cachedBytes; released > 0 {
		budget.used -= released
	}
	budget.cacheBytes += cachedBytes
	budget.owner = nil
	budget.notifyLocked()
	budget.mu.Unlock()
}

func (budget *assetMemoryBudget) claimCache(bytes int64, owner *assetCaptureBudget) bool {
	if budget == nil || bytes <= 0 {
		return true
	}
	budget.mu.Lock()
	if budget.cacheBytes < bytes {
		budget.mu.Unlock()
		return false
	}
	if budget.owner == nil && budget.reserved == 0 {
		budget.owner = owner
	}
	if budget.owner != owner {
		budget.mu.Unlock()
		return false
	}
	budget.cacheBytes -= bytes
	budget.notifyLocked()
	budget.mu.Unlock()
	return true
}

func (budget *assetMemoryBudget) releaseCache(bytes int64) {
	if budget == nil || bytes <= 0 {
		return
	}
	budget.mu.Lock()
	if bytes > budget.cacheBytes {
		bytes = budget.cacheBytes
	}
	budget.cacheBytes -= bytes
	budget.used -= bytes
	budget.notifyLocked()
	budget.mu.Unlock()
}

func (budget *assetMemoryBudget) notifyLocked() {
	close(budget.changed)
	budget.changed = make(chan struct{})
}

func (budget *assetMemoryBudget) close() {
	if budget != nil && budget.releaseGoLimit != nil {
		budget.releaseGoLimit()
		budget.releaseGoLimit = nil
	}
}

var goMemoryLimits = struct {
	sync.Mutex
	nextID   uint64
	original int64
	active   map[uint64]int64
}{active: make(map[uint64]int64)}

func acquireGoMemoryLimit(limit int64) func() {
	goMemoryLimits.Lock()
	goMemoryLimits.nextID++
	id := goMemoryLimits.nextID
	if len(goMemoryLimits.active) == 0 {
		goMemoryLimits.original = debug.SetMemoryLimit(limit)
	}
	goMemoryLimits.active[id] = limit
	applyActiveGoMemoryLimitLocked()
	goMemoryLimits.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			goMemoryLimits.Lock()
			delete(goMemoryLimits.active, id)
			if len(goMemoryLimits.active) == 0 {
				debug.SetMemoryLimit(goMemoryLimits.original)
			} else {
				applyActiveGoMemoryLimitLocked()
			}
			goMemoryLimits.Unlock()
		})
	}
}

func applyActiveGoMemoryLimitLocked() {
	var limit int64
	first := true
	for _, current := range goMemoryLimits.active {
		if first || current < limit {
			limit = current
			first = false
		}
	}
	if !first {
		debug.SetMemoryLimit(limit)
	}
}
