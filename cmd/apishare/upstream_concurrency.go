package main

import (
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/gin-gonic/gin"
)

var errUpstreamAtCapacity = errors.New("网关侧上游并发已达上限，请稍后重试（0 表示不限）")

func validateUpstreamConcurrency(n int) error {
	if n < 0 || n > 1024 {
		return errors.New("最大并发需在 0 到 1024 之间，0 表示不限")
	}
	return nil
}

type upstreamConcurrencyKey struct {
	database   *sql.DB
	upstream   int64
	credential string
}

type upstreamConcurrencyState struct{ active atomic.Int64 }

// Routing snapshots contain only configuration, never mutable limiter state.
// The RWMutex protects map membership; counters use atomics under a read lock.
// Holding that lock through CAS/decrement prevents deleting a zero-count entry
// while another caller is acquiring it. Write locks only create/prune entries.
var upstreamConcurrencyRegistry = struct {
	sync.RWMutex
	states map[upstreamConcurrencyKey]*upstreamConcurrencyState
}{states: make(map[upstreamConcurrencyKey]*upstreamConcurrencyState)}

func upstreamConcurrencyAtCapacity(key upstreamConcurrencyKey, limit int) bool {
	if limit == 0 {
		return false
	}
	upstreamConcurrencyRegistry.RLock()
	state := upstreamConcurrencyRegistry.states[key]
	full := state != nil && state.active.Load() >= int64(limit)
	upstreamConcurrencyRegistry.RUnlock()
	return full
}

func (up *Upstream) upstreamAtCapacity() bool {
	return up != nil && upstreamConcurrencyAtCapacity(upstreamConcurrencyKey{database: db, upstream: up.ID}, up.MaxConcurrency)
}

func (up *Upstream) keyAtCapacity() bool {
	return up != nil && up.selectedKeyID != "" && upstreamConcurrencyAtCapacity(upstreamConcurrencyKey{db, up.ID, up.selectedKeyID}, up.selectedKeyConcurrency)
}

func (state *upstreamConcurrencyState) acquire(limit int) bool {
	for {
		active := state.active.Load()
		if active >= int64(limit) {
			return false
		}
		if state.active.CompareAndSwap(active, active+1) {
			return true
		}
	}
}

func acquireUpstreamConcurrency(key upstreamConcurrencyKey, limit int) (func(), bool) {
	// Unlimited traffic has zero limiter overhead: no locks, allocations or map
	// entries, and is not counted retroactively if an administrator enables a cap.
	if limit == 0 {
		return noopUpstreamRelease, true
	}
	upstreamConcurrencyRegistry.RLock()
	state := upstreamConcurrencyRegistry.states[key]
	var acquired bool
	if state != nil {
		acquired = state.acquire(limit)
		upstreamConcurrencyRegistry.RUnlock()
	} else {
		upstreamConcurrencyRegistry.RUnlock()
		upstreamConcurrencyRegistry.Lock()
		state = upstreamConcurrencyRegistry.states[key]
		if state == nil {
			state = &upstreamConcurrencyState{}
			upstreamConcurrencyRegistry.states[key] = state
		}
		acquired = state.acquire(limit)
		upstreamConcurrencyRegistry.Unlock()
	}
	if !acquired {
		return nil, false
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			upstreamConcurrencyRegistry.RLock()
			idle := state.active.Add(-1) == 0
			upstreamConcurrencyRegistry.RUnlock()
			if idle {
				upstreamConcurrencyRegistry.Lock()
				if upstreamConcurrencyRegistry.states[key] == state && state.active.Load() == 0 {
					// Prune every idle entry, including deleted suppliers/keys and
					// old DBs. Never discard in-flight counts on a limit edit.
					delete(upstreamConcurrencyRegistry.states, key)
				}
				upstreamConcurrencyRegistry.Unlock()
			}
		})
	}, true
}

// Acquire both independent constraints without queuing; roll back the supplier
// lease if its selected credential lost the routing/admission race. The captured
// database/key belongs to this lease even if configuration is later replaced.
func (up *Upstream) acquireConcurrency() (func(), error) {
	if up == nil || up.MaxConcurrency == 0 && up.selectedKeyConcurrency == 0 {
		return noopUpstreamRelease, nil
	}
	key := upstreamConcurrencyKey{database: db, upstream: up.ID}
	supplier, ok := acquireUpstreamConcurrency(key, up.MaxConcurrency)
	if !ok {
		return nil, errUpstreamAtCapacity
	}
	credential := noopUpstreamRelease
	if up.selectedKeyID != "" {
		key.credential = up.selectedKeyID
		credential, ok = acquireUpstreamConcurrency(key, up.selectedKeyConcurrency)
		if !ok {
			supplier()
			return nil, errUpstreamAtCapacity
		}
	}
	return func() {
		credential()
		supplier()
	}, nil
}

func noopUpstreamRelease() {}

func writeUpstreamCapacity(c *gin.Context, format clientFormat) {
	c.Header("Retry-After", "1")
	c.Header("X-APISHARE-RateLimit-Source", "upstream-concurrency")
	writeRelayError(c, format, 429, errUpstreamAtCapacity.Error())
}

// A saturated pool is unavailable for routing but is not unhealthy. Keep this
// separate from availableForRelay/credentialAvailable, which drive cooldown UI.
func (up *Upstream) concurrencyAtCapacity(model string) bool {
	if up.upstreamAtCapacity() {
		return true
	}
	if !up.pooledKeys() {
		return up.keyAtCapacity()
	}
	eligible := false
	for _, key := range up.APIKeys {
		if key.Disabled {
			continue
		}
		selected := up.withAPIKey(key)
		if !selected.credentialAvailable(up.mapModel(model)) {
			continue
		}
		eligible = true
		if !selected.keyAtCapacity() {
			return false
		}
	}
	return eligible
}
