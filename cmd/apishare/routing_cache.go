package main

import (
	"database/sql"
	"net/http"
	"strings"
	"sync"
	"time"
)

const routingSnapshotTTL = 30 * time.Second

type credentialCachedHash struct {
	secret string
	hash   [32]byte
}

type upstreamConfig struct {
	modelsRaw, mapRaw, headersRaw string
	keyType, keyBaseURL           string
	models                        map[string]bool
	modelMap                      map[string]string
	headerRules                   []headerRule
	headerError                   error
	keyHashes                     map[string]credentialCachedHash
}

func compileUpstreamConfig(up *Upstream) {
	config := &upstreamConfig{
		modelsRaw: up.Models, mapRaw: up.ModelMap, headersRaw: up.HeaderOverrides,
		keyType: up.Type, keyBaseURL: up.BaseURL,
	}
	if strings.TrimSpace(up.Models) != "" {
		config.models = make(map[string]bool)
		for _, model := range strings.Split(up.Models, ",") {
			config.models[strings.TrimSpace(model)] = true
		}
	}
	config.modelMap, _ = parseModelMap(up.ModelMap)
	config.headerRules, config.headerError = parseHeaderOverrides(up.HeaderOverrides)
	if len(up.APIKeys) > 0 {
		config.keyHashes = make(map[string]credentialCachedHash, len(up.APIKeys))
		for _, key := range up.APIKeys {
			config.keyHashes[key.ID] = credentialCachedHash{
				secret: key.APIKey,
				hash:   computeCredentialConnectionHash(up.Type, up.BaseURL, key.ID, key.APIKey),
			}
		}
	}
	up.config = config
}

func (up *Upstream) applyHeaders(req *http.Request, incoming http.Header) error {
	if up.Type == "cliproxy" {
		// This hop connects to the private SDK listener. Provider headers belong
		// to its executors, including for older rows with saved override rules.
		return nil
	}
	config := up.config
	var rules []headerRule
	if config == nil || config.headersRaw != up.HeaderOverrides {
		var err error
		rules, err = parseHeaderOverrides(up.HeaderOverrides)
		if err != nil {
			return err
		}
	} else {
		if config.headerError != nil {
			return config.headerError
		}
		rules = config.headerRules
	}
	if up.isOpenCode() {
		return applyOpenCodeHeaderRules(req, rules, up.openCodeAPIKey(), incoming)
	}
	if up.Type == "cline" {
		return up.applyClineHeaders(req, rules, incoming)
	}
	return applyHeaderRules(req, rules, up.APIKey, incoming)
}

type routingSnapshot struct {
	database  *sql.DB
	expires   time.Time
	upstreams []Upstream
	byID      map[int64]Upstream
}

var routingCache struct {
	sync.RWMutex
	snapshot *routingSnapshot
}

// Snapshots are immutable. A mutation invalidates the whole snapshot after its
// commit, so requests admitted after an admin save see the new configuration.
func getRoutingSnapshot() (*routingSnapshot, error) {
	routingCache.RLock()
	snapshot := routingCache.snapshot
	if snapshot != nil && snapshot.database == db && time.Now().Before(snapshot.expires) {
		routingCache.RUnlock()
		return snapshot, nil
	}
	routingCache.RUnlock()
	routingCache.Lock()
	defer routingCache.Unlock()
	snapshot = routingCache.snapshot
	if snapshot != nil && snapshot.database == db && time.Now().Before(snapshot.expires) {
		return snapshot, nil
	}
	ups, err := dbListUpstreams()
	if err != nil {
		return nil, err
	}
	eligible := ups[:0]
	for _, up := range ups {
		if validUpstreamType(up.Type) {
			eligible = append(eligible, up)
		}
	}
	ups = eligible
	snapshot = &routingSnapshot{database: db, expires: time.Now().Add(routingSnapshotTTL), upstreams: ups, byID: make(map[int64]Upstream, len(ups))}
	for i := range snapshot.upstreams {
		up := &snapshot.upstreams[i]
		compileUpstreamConfig(up)
		snapshot.byID[up.ID] = *up
	}
	routingCache.snapshot = snapshot
	return snapshot, nil
}

func cachedRoutingUpstream(id int64) (*Upstream, error) {
	snapshot, err := getRoutingSnapshot()
	if err != nil {
		return nil, err
	}
	up, ok := snapshot.byID[id]
	if !ok {
		return nil, sql.ErrNoRows
	}
	return &up, nil // Return a value copy, keeping shared configuration immutable.
}

func invalidateRoutingSnapshot() {
	routingCache.Lock()
	routingCache.snapshot = nil
	routingCache.Unlock()
}
