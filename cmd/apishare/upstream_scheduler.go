package main

import (
	"database/sql"
	"encoding/binary"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

const (
	schedulerBaseWeight      int64 = 10000
	schedulerMinLatencyMS    int64 = 20
	schedulerMaxLatencyMS    int64 = 60000
	schedulerLatencyFreshSec int64 = 600
	schedulerPruneIdleSec    int64 = 3600
	schedulerMaxStates             = 4096
	schedulerLatencySlackMS  int64 = 150
	schedulerHalfOpenPct     int64 = 15
	maxLocalCapacityReroutes       = 32
)

type schedulerMetricKey struct {
	database     *sql.DB
	upstreamID   int64
	credentialID string
}

type schedulerMetricState struct {
	inflight           atomic.Int64
	ewmaLatencyMS      atomic.Int64
	latencyUpdatedUnix atomic.Int64
}

// Keep scheduler telemetry completely separate from upstreamConcurrencyRegistry:
// hard concurrency caps must never create entries for unlimited upstreams.
var upstreamSchedulerRegistry = struct {
	sync.RWMutex
	states     map[schedulerMetricKey]*schedulerMetricState
	stateCount atomic.Int64
}{states: make(map[schedulerMetricKey]*schedulerMetricState)}

func getOrCreateSchedulerState(key schedulerMetricKey) *schedulerMetricState {
	upstreamSchedulerRegistry.RLock()
	st := upstreamSchedulerRegistry.states[key]
	upstreamSchedulerRegistry.RUnlock()
	if st != nil {
		return st
	}
	upstreamSchedulerRegistry.Lock()
	st = upstreamSchedulerRegistry.states[key]
	if st == nil {
		if len(upstreamSchedulerRegistry.states) > schedulerMaxStates {
			nowUnix := time.Now().Unix()
			for k, v := range upstreamSchedulerRegistry.states {
				if k.database != db || (v.inflight.Load() <= 0 && nowUnix-v.latencyUpdatedUnix.Load() > schedulerPruneIdleSec) {
					delete(upstreamSchedulerRegistry.states, k)
				}
			}
		}
		st = &schedulerMetricState{}
		upstreamSchedulerRegistry.states[key] = st
		upstreamSchedulerRegistry.stateCount.Store(int64(len(upstreamSchedulerRegistry.states)))
	}
	upstreamSchedulerRegistry.Unlock()
	return st
}

func loadSchedulerState(key schedulerMetricKey) *schedulerMetricState {
	if upstreamSchedulerRegistry.stateCount.Load() == 0 {
		return nil
	}
	upstreamSchedulerRegistry.RLock()
	st := upstreamSchedulerRegistry.states[key]
	upstreamSchedulerRegistry.RUnlock()
	return st
}

func recordSchedulerLatency(st *schedulerMetricState, latencyMS int64, nowUnix int64) {
	if st == nil || latencyMS <= 0 {
		return
	}
	if latencyMS < schedulerMinLatencyMS {
		latencyMS = schedulerMinLatencyMS
	} else if latencyMS > schedulerMaxLatencyMS {
		latencyMS = schedulerMaxLatencyMS
	}
	for {
		old := st.ewmaLatencyMS.Load()
		lastUpdated := st.latencyUpdatedUnix.Load()
		var next int64
		if old <= 0 || nowUnix-lastUpdated > schedulerLatencyFreshSec {
			next = latencyMS
		} else {
			next = (old*3 + latencyMS + 2) / 4
		}
		if st.ewmaLatencyMS.CompareAndSwap(old, next) {
			st.latencyUpdatedUnix.Store(nowUnix)
			return
		}
	}
}

func beginUpstreamTelemetry(up *Upstream) func(latencyMS int64, success bool) {
	if up == nil {
		return func(int64, bool) {}
	}
	supState := getOrCreateSchedulerState(schedulerMetricKey{database: db, upstreamID: up.ID})
	supState.inflight.Add(1)
	var credState *schedulerMetricState
	if up.selectedKeyID != "" {
		credState = getOrCreateSchedulerState(schedulerMetricKey{database: db, upstreamID: up.ID, credentialID: up.selectedKeyID})
		credState.inflight.Add(1)
	}
	var done atomic.Bool
	return func(latencyMS int64, success bool) {
		if !done.CompareAndSwap(false, true) {
			return
		}
		if credState != nil {
			credState.inflight.Add(-1)
		}
		supState.inflight.Add(-1)
		if success && latencyMS > 0 {
			nowUnix := time.Now().Unix()
			recordSchedulerLatency(supState, latencyMS, nowUnix)
			if credState != nil {
				recordSchedulerLatency(credState, latencyMS, nowUnix)
			}
		}
	}
}

func (up *Upstream) schedulerInFlight() int64 {
	if up == nil {
		return 0
	}
	st := loadSchedulerState(schedulerMetricKey{database: db, upstreamID: up.ID, credentialID: up.selectedKeyID})
	if st == nil {
		return 0
	}
	n := st.inflight.Load()
	if n < 0 {
		return 0
	}
	return n
}

func (up *Upstream) schedulerEWMALatencyMS(nowUnix int64) int64 {
	if up == nil {
		return 0
	}
	st := loadSchedulerState(schedulerMetricKey{database: db, upstreamID: up.ID, credentialID: up.selectedKeyID})
	if st == nil {
		return 0
	}
	lat := st.ewmaLatencyMS.Load()
	if lat <= 0 {
		return 0
	}
	updated := st.latencyUpdatedUnix.Load()
	if nowUnix-updated > schedulerLatencyFreshSec {
		return 0
	}
	return lat
}

func (up *Upstream) activeHardConcurrency() int64 {
	if up == nil {
		return 0
	}
	key := upstreamConcurrencyKey{database: db, upstream: up.ID, credential: up.selectedKeyID}
	upstreamConcurrencyRegistry.RLock()
	st := upstreamConcurrencyRegistry.states[key]
	var n int64
	if st != nil {
		n = st.active.Load()
	}
	upstreamConcurrencyRegistry.RUnlock()
	if n < 0 {
		return 0
	}
	return n
}

func (up *Upstream) credentialHalfOpen() bool {
	if up == nil || up.CooldownDisabled || up.selectedKeyID == "" {
		return false
	}
	st := up.keyHealth()
	return st.failures >= up.effectiveCooldownThreshold(true) && !st.until.IsZero() && !time.Now().Before(st.until)
}

func (up *Upstream) isHalfOpen() bool {
	if up == nil || up.CooldownDisabled {
		return false
	}
	if up.selectedKeyID != "" {
		return up.credentialHalfOpen()
	}
	if up.pooledKeys() {
		found := false
		for _, key := range up.APIKeys {
			if key.Disabled {
				continue
			}
			selected := up.withAPIKey(key)
			if !selected.credentialAvailable("") {
				continue
			}
			found = true
			if !selected.credentialHalfOpen() {
				return false
			}
		}
		return found
	}
	upHealth.Lock()
	fails := upHealth.fails[up.ID]
	until := upHealth.until[up.ID]
	upHealth.Unlock()
	return fails >= up.effectiveCooldownThreshold(false) && !until.IsZero() && !time.Now().Before(until)
}

func (up *Upstream) halfOpenBusy() bool {
	return up.isHalfOpen() && up.schedulerInFlight() >= 1
}

func (up *Upstream) schedulerFailureStreak() int {
	if up == nil || up.CooldownDisabled {
		return 0
	}
	if up.selectedKeyID != "" {
		return up.keyHealth().failures
	}
	if up.pooledKeys() {
		minFails := -1
		for _, key := range up.APIKeys {
			if key.Disabled {
				continue
			}
			selected := up.withAPIKey(key)
			if !selected.credentialAvailable("") {
				continue
			}
			f := selected.keyHealth().failures
			if minFails < 0 || f < minFails {
				minFails = f
			}
			if minFails == 0 {
				return 0
			}
		}
		if minFails < 0 {
			return 0
		}
		return minFails
	}
	return healthFails(up.ID)
}

func (up *Upstream) availableCredentialWidth() int64 {
	if up == nil || !up.pooledKeys() {
		return 1
	}
	var width int64
	for _, key := range up.APIKeys {
		if key.Disabled {
			continue
		}
		if up.withAPIKey(key).credentialAvailable("") {
			width++
		}
	}
	if width < 1 {
		return 1
	}
	return width
}

func hasAnyActiveHardConcurrency(snapshot *routingSnapshot, indices []int) bool {
	upstreamConcurrencyRegistry.RLock()
	empty := len(upstreamConcurrencyRegistry.states) == 0
	if !empty {
		for _, idx := range indices {
			u := &snapshot.upstreams[idx]
			if u.MaxConcurrency > 0 {
				if st := upstreamConcurrencyRegistry.states[upstreamConcurrencyKey{database: db, upstream: u.ID}]; st != nil && st.active.Load() > 0 {
					upstreamConcurrencyRegistry.RUnlock()
					return true
				}
			}
		}
	}
	upstreamConcurrencyRegistry.RUnlock()
	return false
}

func applyRelativeLatencyPenalty(w int64, lat, minLat int64) int64 {
	if minLat <= 0 || lat <= minLat+schedulerLatencySlackMS {
		return w
	}
	factor := math.Sqrt(float64(minLat+schedulerLatencySlackMS) / float64(lat+schedulerLatencySlackMS))
	if factor < 0.25 {
		factor = 0.25
	}
	return int64(float64(w) * factor)
}

func pickWeightedUpstream(snapshot *routingSnapshot, indices []int) *Upstream {
	if len(indices) == 1 {
		selected := snapshot.upstreams[indices[0]]
		return &selected
	}
	// Fast path: when no runtime telemetry, failure state, or hard concurrency
	// usage exists, sample directly by configured weight without extra locks.
	if upstreamSchedulerRegistry.stateCount.Load() == 0 &&
		upHealthCount.Load() == 0 &&
		upstreamKeyHealthCount.Load() == 0 &&
		!hasAnyActiveHardConcurrency(snapshot, indices) {
		var total int64
		for _, idx := range indices {
			total += int64(snapshot.upstreams[idx].Weight)
		}
		r := rand.Int64N(total)
		for _, idx := range indices {
			r -= int64(snapshot.upstreams[idx].Weight)
			if r < 0 {
				selected := snapshot.upstreams[idx]
				return &selected
			}
		}
		selected := snapshot.upstreams[indices[len(indices)-1]]
		return &selected
	}

	nowUnix := time.Now().Unix()
	var wBuf [32]int64
	var latBuf [32]int64
	weights := wBuf[:0]
	lats := latBuf[:0]
	if len(indices) > len(wBuf) {
		weights = make([]int64, 0, len(indices))
		lats = make([]int64, 0, len(indices))
	}

	var minLat int64
	for _, idx := range indices {
		u := &snapshot.upstreams[idx]
		lat := u.schedulerEWMALatencyMS(nowUnix)
		lats = append(lats, lat)
		if lat > 0 && (minLat == 0 || lat < minLat) {
			minLat = lat
		}
	}

	var totalWeight int64
	for pos, idx := range indices {
		u := &snapshot.upstreams[idx]
		w := int64(u.Weight) * schedulerBaseWeight
		inflight := u.schedulerInFlight()
		if inflight > 0 {
			width := u.availableCredentialWidth()
			w = w * width / (width + inflight)
		}
		if u.MaxConcurrency > 0 {
			hard := max(inflight, u.activeHardConcurrency())
			if hard > 0 && hard < int64(u.MaxConcurrency) {
				w = w * (int64(u.MaxConcurrency) - hard) / int64(u.MaxConcurrency)
			}
		}
		if !u.CooldownDisabled {
			fails := u.schedulerFailureStreak()
			threshold := u.effectiveCooldownThreshold(u.pooledKeys())
			if fails >= threshold {
				w = w * schedulerHalfOpenPct / 100
			} else if fails > 0 {
				w = w / int64(1+2*fails)
			}
		}
		w = applyRelativeLatencyPenalty(w, lats[pos], minLat)
		if w < 1 {
			w = 1
		}
		weights = append(weights, w)
		totalWeight += w
	}

	r := rand.Int64N(totalWeight)
	for pos, idx := range indices {
		r -= weights[pos]
		if r < 0 {
			selected := snapshot.upstreams[idx]
			return &selected
		}
	}
	selected := snapshot.upstreams[indices[len(indices)-1]]
	return &selected
}

func rendezvousHashUnit(upID int64, credID, skey string) float64 {
	h := fnv.New64a()
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(upID))
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(credID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(skey))
	x := h.Sum64()
	// SplitMix64 finalizer for strong avalanche before mapping to (0, 1).
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return (float64(x>>11) + 0.5) / float64(uint64(1)<<53)
}

func selectWeightedCredential(upID int64, skey string, choices []*Upstream) *Upstream {
	if len(choices) == 1 {
		return choices[0]
	}
	nowUnix := time.Now().Unix()
	var wBuf [32]int64
	var latBuf [32]int64
	weights := wBuf[:0]
	lats := latBuf[:0]
	if len(choices) > len(wBuf) {
		weights = make([]int64, 0, len(choices))
		lats = make([]int64, 0, len(choices))
	}

	var minLat int64
	for _, c := range choices {
		lat := c.schedulerEWMALatencyMS(nowUnix)
		lats = append(lats, lat)
		if lat > 0 && (minLat == 0 || lat < minLat) {
			minLat = lat
		}
	}

	var totalWeight int64
	for i, c := range choices {
		w := schedulerBaseWeight
		inflight := c.schedulerInFlight()
		if inflight > 0 {
			w = w / (1 + inflight)
		}
		if c.selectedKeyConcurrency > 0 {
			hard := max(inflight, c.activeHardConcurrency())
			if hard > 0 && hard < int64(c.selectedKeyConcurrency) {
				w = w * (int64(c.selectedKeyConcurrency) - hard) / int64(c.selectedKeyConcurrency)
			}
		}
		if !c.CooldownDisabled {
			fails := c.keyHealth().failures
			threshold := c.effectiveCooldownThreshold(true)
			if fails >= threshold {
				w = w * schedulerHalfOpenPct / 100
			} else if fails > 0 {
				w = w / int64(1+2*fails)
			}
		}
		w = applyRelativeLatencyPenalty(w, lats[i], minLat)
		if w < 1 {
			w = 1
		}
		weights = append(weights, w)
		totalWeight += w
	}

	if skey != "" {
		bestIdx := 0
		bestScore := -1.0
		for i, c := range choices {
			u := rendezvousHashUnit(upID, c.selectedKeyID, skey)
			score := float64(weights[i]) / -math.Log(u)
			if score > bestScore {
				bestScore = score
				bestIdx = i
			}
		}
		return choices[bestIdx]
	}

	r := rand.Int64N(totalWeight)
	for i, w := range weights {
		r -= w
		if r < 0 {
			return choices[i]
		}
	}
	return choices[len(choices)-1]
}
