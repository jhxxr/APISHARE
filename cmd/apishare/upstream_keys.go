package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A nil proxy inherits the supplier's default. An explicit zero uses the
// deployment's environment, just like proxy_id=0 on a single-key upstream.
type UpstreamCredential struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	APIKey         string `json:"api_key"`
	ProxyID        *int64 `json:"proxy_id"`
	Disabled       bool   `json:"disabled"`
	MaxConcurrency int    `json:"max_concurrency"`
}

type upstreamCredentialView struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	APIKey         string `json:"api_key"`
	KeyMasked      string `json:"key_masked"`
	ProxyID        *int64 `json:"proxy_id"`
	Disabled       bool   `json:"disabled"`
	MaxConcurrency int    `json:"max_concurrency"`
	Healthy        bool   `json:"healthy"`
	Fails          int    `json:"fails"`
	CooldownUntil  string `json:"cooldown_until,omitempty"`
	ActiveRequests int64  `json:"active_requests"`
	EWMALatencyMS  int64  `json:"ewma_latency_ms,omitempty"`
	HalfOpen       bool   `json:"half_open,omitempty"`
}

func (up *Upstream) credentialViews() []upstreamCredentialView {
	out := make([]upstreamCredentialView, 0, len(up.APIKeys))
	nowUnix := time.Now().Unix()
	for _, key := range up.APIKeys {
		selected := up.withAPIKey(key)
		state := selected.keyHealth()
		until := state.until
		if limit := selected.openCodeRateLimit(); limit != nil && limit.until.After(until) {
			until = limit.until
		}
		healthy := !key.Disabled && selected.credentialAvailable("")
		view := upstreamCredentialView{
			ID: key.ID, Name: key.Name, KeyMasked: maskKey(key.APIKey), ProxyID: key.ProxyID,
			MaxConcurrency: key.MaxConcurrency, Disabled: key.Disabled, Healthy: healthy, Fails: selected.relayFailures(),
			ActiveRequests: selected.schedulerInFlight(), EWMALatencyMS: selected.schedulerEWMALatencyMS(nowUnix),
			HalfOpen: healthy && selected.credentialHalfOpen(),
		}
		if !up.CooldownDisabled && time.Now().Before(until) {
			view.CooldownUntil = until.UTC().Format(time.RFC3339)
		}
		out = append(out, view)
	}
	return out
}

func (up *Upstream) normalizeAPIKeys(previous *Upstream) error {
	if err := validateUpstreamConcurrency(up.MaxConcurrency); err != nil {
		return err
	}
	if up.KeyProxyMode != "" && up.KeyProxyMode != "shared" && up.KeyProxyMode != "individual" {
		return errors.New("密钥代理模式必须为 shared 或 individual")
	}
	if len(up.APIKeys) == 0 {
		return nil
	}
	if up.Type == "cliproxy" {
		return errors.New("CLIProxyAPI 请使用账号池管理多个账号及其代理")
	}
	if len(up.APIKeys) > 256 {
		return errors.New("每个供应商最多配置 256 把密钥")
	}
	saved := make(map[string]string)
	if previous != nil {
		for _, key := range previous.APIKeys {
			saved[key.ID] = key.APIKey
		}
		if len(previous.APIKeys) == 0 {
			saved["legacy"] = previous.APIKey
		}
	}
	ids, secrets := make(map[string]bool), make(map[string]bool)
	// Work on a copy: routing snapshots and duplicated rows share backing slices.
	up.APIKeys = append([]UpstreamCredential(nil), up.APIKeys...)
	for i := range up.APIKeys {
		key := &up.APIKeys[i]
		if err := validateUpstreamConcurrency(key.MaxConcurrency); err != nil {
			return fmt.Errorf("第 %d 把密钥：%w", i+1, err)
		}
		key.ID, key.Name, key.APIKey = strings.TrimSpace(key.ID), strings.TrimSpace(key.Name), strings.TrimSpace(key.APIKey)
		if key.ID == "" {
			key.ID = randHex(12)
		}
		if len(key.ID) > 64 || strings.ContainsAny(key.ID, " \t\r\n") || ids[key.ID] {
			return errors.New("密钥标识无效或重复")
		}
		ids[key.ID] = true
		if key.APIKey == "" {
			key.APIKey = saved[key.ID]
		}
		if key.APIKey == "" {
			return fmt.Errorf("第 %d 把密钥不能为空；已保存的密钥可留空保留", i+1)
		}
		if secrets[key.APIKey] {
			return errors.New("同一供应商不能重复添加相同密钥")
		}
		secrets[key.APIKey] = true
		if key.ProxyID != nil && *key.ProxyID < 0 {
			return errors.New("密钥代理请选择跟随默认、系统连接或有效代理")
		}
	}
	// Keep the legacy column useful to older integrations. Actual requests
	// always resolve a credential and its proxy together.
	up.APIKey = up.APIKeys[0].APIKey
	return nil
}

func (up *Upstream) validateAPIKeyProxies(previous *Upstream) error {
	for _, key := range up.APIKeys {
		if key.ProxyID == nil || *key.ProxyID == 0 {
			continue
		}
		// An unchanged disabled proxy must not prevent renaming a supplier.
		unchanged := false
		if previous != nil {
			for _, old := range previous.APIKeys {
				if old.ID == key.ID && old.ProxyID != nil && *old.ProxyID == *key.ProxyID {
					unchanged = true
					break
				}
			}
		}
		if !unchanged {
			if err := validateUpstreamProxy(*key.ProxyID); err != nil {
				return fmt.Errorf("密钥 %s：%w", key.Name, err)
			}
		}
	}
	return nil
}

func (up *Upstream) withAPIKey(key UpstreamCredential) *Upstream {
	copy := *up
	copy.APIKey, copy.selectedKeyID = key.APIKey, key.ID
	// Capture the selected limit by value: the APIKeys slice is shared by
	// immutable routing snapshots and must never be mutated on the relay path.
	copy.selectedKeyConcurrency = key.MaxConcurrency
	if up.KeyProxyMode == "individual" && key.ProxyID != nil {
		copy.ProxyID = *key.ProxyID
	}
	return &copy
}

func (up *Upstream) pooledKeys() bool {
	return len(up.APIKeys) > 0 && up.selectedKeyID == ""
}

type credentialHealthKey struct {
	database   *sql.DB
	upstreamID int64
	connection [32]byte
}

type credentialHealth struct {
	failures int
	until    time.Time
	failedAt time.Time
	cooledAt time.Time
}

var upstreamKeyHealthCount atomic.Int64

var upstreamKeyHealth = struct {
	sync.Mutex
	entries map[credentialHealthKey]credentialHealth
}{entries: make(map[credentialHealthKey]credentialHealth)}

func computeCredentialConnectionHash(typ, baseURL, keyID, secret string) [32]byte {
	h := sha256.New()
	var lenBuf [8]byte
	for _, field := range [4]string{typ, baseURL, keyID, secret} {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(field)))
		_, _ = h.Write(lenBuf[:])
		_, _ = io.WriteString(h, field)
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func (up *Upstream) credentialHealthKey() credentialHealthKey {
	if cfg := up.config; cfg != nil && cfg.keyType == up.Type && cfg.keyBaseURL == up.BaseURL {
		if entry, ok := cfg.keyHashes[up.selectedKeyID]; ok && entry.secret == up.APIKey {
			return credentialHealthKey{db, up.ID, entry.hash}
		}
	}
	return credentialHealthKey{db, up.ID, computeCredentialConnectionHash(up.Type, up.BaseURL, up.selectedKeyID, up.APIKey)}
}

func (up *Upstream) keyHealth() credentialHealth {
	upstreamKeyHealth.Lock()
	defer upstreamKeyHealth.Unlock()
	return upstreamKeyHealth.entries[up.credentialHealthKey()]
}

func (up *Upstream) markRelayFailure(status int, retryAfter time.Time, startedAt ...time.Time) {
	if up == nil || up.CooldownDisabled {
		return
	}
	var started time.Time
	if len(startedAt) > 0 {
		started = startedAt[0]
	}
	if up.selectedKeyID == "" {
		healthMarkFailureAt(up, up.ID, retryAfter, started)
		return
	}
	now := time.Now()
	upstreamKeyHealth.Lock()
	defer upstreamKeyHealth.Unlock()
	key := up.credentialHealthKey()
	state := upstreamKeyHealth.entries[key]
	// Cohort protection: failures from requests started before or at the instant
	// cooldown began must not compound backoff straight to the maximum cap.
	if !started.IsZero() && !state.cooledAt.IsZero() && !started.After(state.cooledAt) && now.Before(state.until) {
		if retryAfter.After(state.until) {
			state.until = retryAfter
		}
		if now.After(state.failedAt) {
			state.failedAt = now
		}
		upstreamKeyHealth.entries[key] = state
		upstreamKeyHealthCount.Store(int64(len(upstreamKeyHealth.entries)))
		return
	}
	state.failures++
	// A failed pooled credential cools immediately by default so other sessions
	// do not keep hitting the same rejected key while failover is in progress.
	if delay, cool := up.cooldownBackoff(state.failures, true); cool {
		until := now.Add(delay)
		if retryAfter.After(until) {
			until = retryAfter
		}
		if until.After(state.until) {
			state.until = until
		}
		state.cooledAt = now
	} else if !retryAfter.IsZero() && retryAfter.After(state.until) {
		state.until = retryAfter
		state.cooledAt = now
	}
	state.failedAt = now
	upstreamKeyHealth.entries[key] = state
	for previous, value := range upstreamKeyHealth.entries {
		if previous.database != db || now.Sub(value.failedAt) > 24*time.Hour && now.After(value.until) {
			delete(upstreamKeyHealth.entries, previous)
		}
	}
	upstreamKeyHealthCount.Store(int64(len(upstreamKeyHealth.entries)))
}

func (up *Upstream) markRelaySuccess(startedAt ...time.Time) {
	if up.selectedKeyID == "" {
		healthMarkSuccessAt(up.ID, startedAt...)
		return
	}
	upstreamKeyHealth.Lock()
	if len(startedAt) > 0 && upstreamKeyHealth.entries[up.credentialHealthKey()].failedAt.After(startedAt[0]) {
		upstreamKeyHealth.Unlock()
		return
	}
	delete(upstreamKeyHealth.entries, up.credentialHealthKey())
	upstreamKeyHealthCount.Store(int64(len(upstreamKeyHealth.entries)))
	upstreamKeyHealth.Unlock()
}

func (up *Upstream) credentialAvailable(model string) bool {
	if !up.CooldownDisabled && (time.Now().Before(up.keyHealth().until) || up.openCodeRateLimit(model) != nil) {
		return false
	}
	if up.ProxyID != 0 {
		p, err := dbGetOutboundProxy(up.ProxyID)
		return err == nil && p.Enabled
	}
	return true
}

func (up *Upstream) triedKey() string {
	return fmt.Sprintf("%d:%s", up.ID, up.selectedKeyID)
}

func keyAffinityGet(skey string, upstreamID int64) string {
	if skey == "" || db == nil {
		return ""
	}
	nowUnix := time.Now().Unix()
	lookup := keyAffinityLookup{skey: skey, upstreamID: upstreamID}

	affinityStoreCache.Lock()
	defer affinityStoreCache.Unlock()
	syncAffinityCacheLocked()

	if entry, ok := affinityStoreCache.keys[lookup]; ok {
		if entry.notFound || nowUnix >= entry.memExp {
			return ""
		}
		return entry.credentialID
	}

	var id string
	var exp int64
	err := db.QueryRow(`SELECT credential_id, expires_at FROM upstream_key_affinity WHERE skey=? AND upstream_id=? AND expires_at>?`,
		skey, upstreamID, nowUnix).Scan(&id, &exp)
	if len(affinityStoreCache.keys) >= maxCachedAffinityEntries {
		clear(affinityStoreCache.keys)
	}
	if err != nil || id == "" {
		affinityStoreCache.keys[lookup] = cachedKeyAffinity{notFound: true}
		return ""
	}
	affinityStoreCache.keys[lookup] = cachedKeyAffinity{credentialID: id, memExp: exp, dbExp: exp}
	return id
}

func keyAffinitySet(skey string, up *Upstream) {
	if skey == "" || up == nil || up.selectedKeyID == "" || db == nil {
		return
	}
	ttl := affinityTTL()
	now := time.Now()
	nowUnix := now.Unix()
	exp := now.Add(ttl).Unix()
	slideStep := affinitySlideThreshold(ttl)
	lookup := keyAffinityLookup{skey: skey, upstreamID: up.ID}

	affinityStoreCache.Lock()
	defer affinityStoreCache.Unlock()
	syncAffinityCacheLocked()

	if entry, ok := affinityStoreCache.keys[lookup]; ok && !entry.notFound && entry.credentialID == up.selectedKeyID && entry.dbExp > nowUnix && exp-entry.dbExp < slideStep {
		entry.memExp = exp
		affinityStoreCache.keys[lookup] = entry
		return
	}
	if err := execAffinityDBLocked(`INSERT INTO upstream_key_affinity(skey,upstream_id,credential_id,expires_at) VALUES(?,?,?,?)
		ON CONFLICT(skey,upstream_id) DO UPDATE SET credential_id=excluded.credential_id,expires_at=excluded.expires_at`,
		skey, up.ID, up.selectedKeyID, exp); err == nil {
		if len(affinityStoreCache.keys) >= maxCachedAffinityEntries {
			clear(affinityStoreCache.keys)
		}
		affinityStoreCache.keys[lookup] = cachedKeyAffinity{credentialID: up.selectedKeyID, memExp: exp, dbExp: exp}
	}
}

func (up *Upstream) selectAPIKey(skey, model string, tried map[string]bool) *Upstream {
	selected, _ := up.selectAPIKeyWithAffinity(skey, model, tried)
	return selected
}

func (up *Upstream) selectAPIKeyWithAffinity(skey, model string, tried map[string]bool) (*Upstream, bool) {
	if !up.pooledKeys() {
		return up, false
	}
	preferred := ""
	if skey != "" {
		preferred = keyAffinityGet(skey, up.ID)
	}
	preserveAffinity := false
	var choices []*Upstream
	var probingChoices []*Upstream
	mappedModel := up.mapModel(model)
	for _, key := range up.APIKeys {
		if key.Disabled {
			continue
		}
		selected := up.withAPIKey(key)
		if tried[selected.triedKey()] || !selected.credentialAvailable(mappedModel) {
			continue
		}
		if selected.keyAtCapacity() {
			if key.ID == preferred {
				preserveAffinity = true
			}
			continue
		}
		if key.ID == preferred {
			keyAffinitySet(skey, selected)
			return selected, false
		}
		if selected.credentialHalfOpen() && selected.schedulerInFlight() >= 1 {
			probingChoices = append(probingChoices, selected)
			continue
		}
		choices = append(choices, selected)
	}
	if len(choices) == 0 {
		choices = probingChoices
	}
	if len(choices) == 0 {
		return nil, preserveAffinity
	}
	selected := selectWeightedCredential(up.ID, skey, choices)
	if !preserveAffinity {
		keyAffinitySet(skey, selected)
	}
	return selected, preserveAffinity
}

// Both levels of affinity are scoped by the gateway key. Exhaust credentials
// in the sticky supplier before moving to another supplier, within the existing
// retry budget. Every selected copy carries the matching secret and egress.
func pickSessionUpstream(format clientFormat, model, skey string, tried map[int64]bool, triedKeys map[string]bool, nativeOnly bool, request *canonReq) (*Upstream, error) {
	capacity := false
	preserveSupplierAffinity := false
	for {
		var up *Upstream
		if skey != "" {
			if id, ok := affinityGet(skey); ok && !tried[id] {
				if candidate, err := cachedRoutingUpstream(id); err == nil && candidate.Enabled && candidate.Weight > 0 &&
					candidate.servesModel(model) && candidate.availableForRelay(model) && (!nativeOnly || supportsNativeEndpoint(candidate, format)) {
					if candidate.concurrencyAtCapacity(model) {
						capacity = true
						preserveSupplierAffinity = true
					} else {
						up = candidate
					}
				}
			}
		}
		if up == nil {
			var err error
			up, err = pickUpstream(format, model, tried, nativeOnly, request)
			if err != nil {
				if capacity {
					return nil, errUpstreamAtCapacity
				}
				return nil, err
			}
		}
		selected, _ := up.selectAPIKeyWithAffinity(skey, model, triedKeys)
		if selected == nil {
			capacity = capacity || up.concurrencyAtCapacity(model)
			tried[up.ID] = true
			continue
		}
		if up.pooledKeys() {
			triedKeys[selected.triedKey()] = true
		} else {
			tried[up.ID] = true
		}
		if skey != "" && !preserveSupplierAffinity {
			affinitySet(skey, selected.ID)
		}
		return selected, nil
	}
}

// Admin probes are deterministic and may inspect a cooling credential. They
// do not mutate live session bindings or health.
func (up *Upstream) probeAPIKey(id string) (*Upstream, error) {
	if !up.pooledKeys() {
		return up, nil
	}
	for _, key := range up.APIKeys {
		if id != "" && key.ID == id || id == "" && !key.Disabled {
			return up.withAPIKey(key), nil
		}
	}
	return nil, errors.New("请选择可用的密钥")
}

func (up *Upstream) redactAPIKeys(message string) string {
	message = redactModelTestError(message, up.APIKey)
	for _, key := range up.APIKeys {
		message = redactModelTestError(message, key.APIKey)
	}
	return message
}

func (up *Upstream) resetAPIKeyCooldowns() {
	for _, key := range up.APIKeys {
		selected := up.withAPIKey(key)
		selected.markRelaySuccess()
		if selected.isOpenCode() {
			rateKey := selected.openCodeRateKey()
			exitKey, hasExit := selected.openCodeFreeExitKey()
			openCodeRates.Lock()
			delete(openCodeRates.entries, rateKey)
			if hasExit {
				delete(openCodeRates.entries, exitKey)
			}
			openCodeRates.Unlock()
		}
	}
}

func (up *Upstream) clearCooldowns() {
	if up == nil {
		return
	}
	healthMarkSuccess(up.ID)
	up.resetAPIKeyCooldowns()
	if up.isOpenCode() {
		rateKey := up.openCodeRateKey()
		exitKey, hasExit := up.openCodeFreeExitKey()
		openCodeRates.Lock()
		delete(openCodeRates.entries, rateKey)
		if hasExit {
			delete(openCodeRates.entries, exitKey)
		}
		openCodeRates.Unlock()
	}
}

func (up *Upstream) cooldownUntil() time.Time {
	if up == nil || up.CooldownDisabled {
		return time.Time{}
	}
	now := time.Now()
	if up.pooledKeys() {
		var earliest time.Time
		hasEnabled := false
		for _, key := range up.APIKeys {
			if key.Disabled {
				continue
			}
			hasEnabled = true
			selected := up.withAPIKey(key)
			if selected.credentialAvailable("") {
				return time.Time{}
			}
			until := selected.keyHealth().until
			if limit := selected.openCodeRateLimit(); limit != nil && limit.until.After(until) {
				until = limit.until
			}
			if until.After(now) && (earliest.IsZero() || until.Before(earliest)) {
				earliest = until
			}
		}
		if !hasEnabled {
			return time.Time{}
		}
		return earliest
	}
	upHealth.Lock()
	until := upHealth.until[up.ID]
	upHealth.Unlock()
	if limit := up.openCodeRateLimit(); limit != nil && limit.until.After(until) {
		until = limit.until
	}
	if until.After(now) {
		return until
	}
	return time.Time{}
}

func retryAfterHeader(header http.Header) time.Time {
	return openCodeRetryAfter(header.Get("Retry-After"), time.Now())
}
