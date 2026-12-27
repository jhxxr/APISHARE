package main

import (
	"database/sql"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	sqlite "modernc.org/sqlite"
)

const (
	cacheDomainKeys uint32 = 1 << iota
	cacheDomainProxies
	cacheDomainSettings
	cacheDomainUserConfigs
	cacheDomainAffinity
	cacheDomainAll = ^uint32(0)
)

var (
	keysCacheGen        atomic.Uint64
	proxiesCacheGen     atomic.Uint64
	settingsCacheGen    atomic.Uint64
	userConfigsCacheGen atomic.Uint64
	affinityCacheGen    atomic.Uint64
)

func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		hr, ok := conn.(sqlite.HookRegisterer)
		if !ok {
			return nil
		}
		var pending uint32
		hr.RegisterPreUpdateHook(func(d sqlite.SQLitePreUpdateData) {
			pending |= cacheDomainForTable(d.TableName)
		})
		hr.RegisterCommitHook(func() int32 {
			if bits := pending; bits != 0 {
				pending = 0
				bumpCacheDomains(bits)
			}
			return 0
		})
		hr.RegisterRollbackHook(func() {
			pending = 0
		})
		return nil
	})
}

func cacheDomainForTable(table string) uint32 {
	switch table {
	case "api_keys", "api_key_model_quotas", "xauth_users":
		return cacheDomainKeys
	case "outbound_proxies":
		return cacheDomainProxies
	case "settings":
		return cacheDomainSettings
	case "user_agent_purge_configs", "user_request_redaction_configs":
		return cacheDomainUserConfigs
	case "session_affinity", "upstream_key_affinity":
		return cacheDomainAffinity
	case "sqlite_master", "sqlite_schema":
		return cacheDomainAll
	default:
		return 0
	}
}

func bumpCacheDomains(bits uint32) {
	if bits&cacheDomainKeys != 0 {
		keysCacheGen.Add(1)
	}
	if bits&cacheDomainProxies != 0 {
		proxiesCacheGen.Add(1)
	}
	if bits&cacheDomainSettings != 0 {
		settingsCacheGen.Add(1)
	}
	if bits&cacheDomainUserConfigs != 0 {
		userConfigsCacheGen.Add(1)
	}
	if bits&cacheDomainAffinity != 0 {
		affinityCacheGen.Add(1)
	}
}

func invalidateAllDBCaches() {
	bumpCacheDomains(cacheDomainAll)
}

// ---------- Read-Only Concurrent Pool (WAL) ----------

type readDBBinding struct {
	primary *sql.DB
	ro      *sql.DB
}

var (
	readPoolMu      sync.Mutex
	readPoolBinding atomic.Pointer[readDBBinding]
)

const sqliteCommonPragmas = "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=cache_size(-32000)&_pragma=temp_store(MEMORY)"

func enableReadDB(path string) error {
	readPoolMu.Lock()
	defer readPoolMu.Unlock()
	closeReadDBLocked()
	if db == nil || path == "" || path == ":memory:" {
		return nil
	}
	dsn := "file:" + filepathToSlash(path) + "?" + sqliteCommonPragmas + "&_pragma=query_only(ON)"
	ro, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	workers := max(4, runtime.NumCPU())
	ro.SetMaxOpenConns(workers)
	ro.SetMaxIdleConns(workers)
	if err := ro.Ping(); err != nil {
		_ = ro.Close()
		return err
	}
	readPoolBinding.Store(&readDBBinding{primary: db, ro: ro})
	return nil
}

func closeReadDB() {
	readPoolMu.Lock()
	defer readPoolMu.Unlock()
	closeReadDBLocked()
}

func closeReadDBLocked() {
	old := readPoolBinding.Swap(nil)
	if old != nil && old.ro != nil {
		_ = old.ro.Close()
	}
}

// roDB returns the concurrent read-only pool when bound to the active db, or
// falls back seamlessly to db (preserving single-handle cleanup in tests).
func roDB() *sql.DB {
	if binding := readPoolBinding.Load(); binding != nil && binding.primary == db && binding.ro != nil {
		return binding.ro
	}
	return db
}

// ---------- Coherent API Key Cache ----------

type apiKeyCompiled struct {
	modelsRaw string
	ids       []string
	allowed   map[string]struct{}
}

func (ak *ApiKey) compileModels() {
	if ak == nil {
		return
	}
	ids := keyModelIDs(ak.Models)
	allowed := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		allowed[id] = struct{}{}
	}
	ak.compiled = &apiKeyCompiled{
		modelsRaw: ak.Models,
		ids:       ids,
		allowed:   allowed,
	}
}

func cloneApiKey(src ApiKey) *ApiKey {
	dst := src
	if src.ModelQuotas != nil {
		dst.ModelQuotas = make(map[string]ModelQuota, len(src.ModelQuotas))
		for k, v := range src.ModelQuotas {
			dst.ModelQuotas[k] = v
		}
	}
	if src.XAuthUser != nil {
		u := *src.XAuthUser
		dst.XAuthUser = &u
	}
	return &dst
}

const maxCachedAPIKeys = 8192

var apiKeyStoreCache = struct {
	sync.RWMutex
	database *sql.DB
	gen      uint64
	bySecret map[string]ApiKey
	byID     map[int64]ApiKey
	missing  map[string]struct{}
}{}

func resetAPIKeyCacheLocked(database *sql.DB, gen uint64) {
	apiKeyStoreCache.database = database
	apiKeyStoreCache.gen = gen
	apiKeyStoreCache.bySecret = make(map[string]ApiKey, 32)
	apiKeyStoreCache.byID = make(map[int64]ApiKey, 32)
	apiKeyStoreCache.missing = make(map[string]struct{}, 16)
}

// cachedKeyBySecret returns an immutable ApiKey value on the auth hot path
// without allocating map clones when present in the generation-coherent cache.
func cachedKeyBySecret(secret string) (ApiKey, error) {
	if db == nil {
		return ApiKey{}, errors.New("database is not initialized")
	}
	gen := keysCacheGen.Load()
	apiKeyStoreCache.RLock()
	if apiKeyStoreCache.database == db && apiKeyStoreCache.gen == gen {
		if ak, ok := apiKeyStoreCache.bySecret[secret]; ok {
			apiKeyStoreCache.RUnlock()
			return ak, nil
		}
		if _, miss := apiKeyStoreCache.missing[secret]; miss {
			apiKeyStoreCache.RUnlock()
			return ApiKey{}, sql.ErrNoRows
		}
	}
	apiKeyStoreCache.RUnlock()

	loaded, err := loadUncachedKeyBySecret(secret)
	apiKeyStoreCache.Lock()
	nowGen := keysCacheGen.Load()
	if apiKeyStoreCache.database != db || apiKeyStoreCache.gen != nowGen {
		resetAPIKeyCacheLocked(db, nowGen)
	}
	if nowGen == gen {
		if err == nil && loaded != nil {
			loaded.compileModels()
			if len(apiKeyStoreCache.bySecret) >= maxCachedAPIKeys {
				resetAPIKeyCacheLocked(db, nowGen)
			}
			snapshot := *cloneApiKey(*loaded)
			apiKeyStoreCache.bySecret[secret] = snapshot
			apiKeyStoreCache.byID[snapshot.ID] = snapshot
			apiKeyStoreCache.Unlock()
			return snapshot, nil
		}
		if errors.Is(err, sql.ErrNoRows) {
			if len(apiKeyStoreCache.missing) >= maxCachedAPIKeys {
				clear(apiKeyStoreCache.missing)
			}
			apiKeyStoreCache.missing[secret] = struct{}{}
		}
	}
	apiKeyStoreCache.Unlock()
	if err != nil {
		return ApiKey{}, err
	}
	loaded.compileModels()
	return *loaded, nil
}

func cachedKeyByID(id int64) (*ApiKey, error) {
	if db == nil {
		return nil, errors.New("database is not initialized")
	}
	gen := keysCacheGen.Load()
	apiKeyStoreCache.RLock()
	if apiKeyStoreCache.database == db && apiKeyStoreCache.gen == gen {
		if ak, ok := apiKeyStoreCache.byID[id]; ok {
			apiKeyStoreCache.RUnlock()
			return cloneApiKey(ak), nil
		}
	}
	apiKeyStoreCache.RUnlock()

	loaded, err := loadUncachedKeyByID(id)
	if err != nil {
		return nil, err
	}
	loaded.compileModels()
	apiKeyStoreCache.Lock()
	nowGen := keysCacheGen.Load()
	if apiKeyStoreCache.database != db || apiKeyStoreCache.gen != nowGen {
		resetAPIKeyCacheLocked(db, nowGen)
	}
	if nowGen == gen {
		if len(apiKeyStoreCache.byID) >= maxCachedAPIKeys {
			resetAPIKeyCacheLocked(db, nowGen)
		}
		snapshot := *cloneApiKey(*loaded)
		apiKeyStoreCache.byID[snapshot.ID] = snapshot
		apiKeyStoreCache.bySecret[snapshot.Key] = snapshot
	}
	apiKeyStoreCache.Unlock()
	return loaded, nil
}

func loadUncachedKeyBySecret(key string) (*ApiKey, error) {
	tx, err := roDB().Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row := tx.QueryRow(`SELECT k.id,k.name,k.key,k.quota_usd,k.used_usd,k.qps,k.concurrency,k.rpm,k.tpm,k.enabled,k.note,k.created_at,k.show_on_home,k.models,k.shared_used_usd,
		COALESCE(u.sub,''),COALESCE(u.email,''),COALESCE(u.name,''),COALESCE(u.last_login_at,'')
		FROM api_keys k LEFT JOIN xauth_users u ON u.key_id=k.id WHERE k.key=? LIMIT 1`, key)
	ak, err := scanJoinedAPIKey(row)
	if err != nil {
		return nil, err
	}
	if err := dbLoadModelQuotas(tx, ak); err != nil {
		return nil, err
	}
	return ak, tx.Commit()
}

func loadUncachedKeyByID(id int64) (*ApiKey, error) {
	tx, err := roDB().Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row := tx.QueryRow(`SELECT k.id,k.name,k.key,k.quota_usd,k.used_usd,k.qps,k.concurrency,k.rpm,k.tpm,k.enabled,k.note,k.created_at,k.show_on_home,k.models,k.shared_used_usd,
		COALESCE(u.sub,''),COALESCE(u.email,''),COALESCE(u.name,''),COALESCE(u.last_login_at,'')
		FROM api_keys k LEFT JOIN xauth_users u ON u.key_id=k.id WHERE k.id=? LIMIT 1`, id)
	ak, err := scanJoinedAPIKey(row)
	if err != nil {
		return nil, err
	}
	if err := dbLoadModelQuotas(tx, ak); err != nil {
		return nil, err
	}
	return ak, tx.Commit()
}

func scanJoinedAPIKey(row *sql.Row) (*ApiKey, error) {
	ak := &ApiKey{}
	var enabled, home int
	var sub, email, uname, lastLogin string
	if err := row.Scan(&ak.ID, &ak.Name, &ak.Key, &ak.QuotaUSD, &ak.UsedUSD, &ak.QPS,
		&ak.Concurrency, &ak.RPM, &ak.TPM, &enabled, &ak.Note, &ak.CreatedAt, &home, &ak.Models, &ak.SharedUsedUSD,
		&sub, &email, &uname, &lastLogin); err != nil {
		return nil, err
	}
	ak.Enabled = enabled == 1
	ak.ShowOnHome = home == 1
	if sub != "" {
		ak.XAuthUser = &XAuthKeyUser{Sub: sub, Email: email, Name: uname, LastLoginAt: lastLogin}
	}
	return ak, nil
}

// ---------- Coherent Outbound Proxy Cache ----------

type cachedProxyRecord struct {
	notFound    bool
	raw         OutboundProxy
	normalized  OutboundProxy
	normErr     error
	fingerprint [32]byte
}

var outboundProxyStoreCache = struct {
	sync.RWMutex
	database *sql.DB
	gen      uint64
	entries  map[int64]cachedProxyRecord
}{}

func getCachedProxyRecord(id int64) (cachedProxyRecord, error) {
	if db == nil {
		return cachedProxyRecord{}, errors.New("database is not initialized")
	}
	gen := proxiesCacheGen.Load()
	outboundProxyStoreCache.RLock()
	if outboundProxyStoreCache.database == db && outboundProxyStoreCache.gen == gen {
		if rec, ok := outboundProxyStoreCache.entries[id]; ok {
			outboundProxyStoreCache.RUnlock()
			if rec.notFound {
				return cachedProxyRecord{}, sql.ErrNoRows
			}
			return rec, nil
		}
	}
	outboundProxyStoreCache.RUnlock()

	var raw OutboundProxy
	var enabled int
	err := roDB().QueryRow(`SELECT id,name,url,username,password,enabled,created_at FROM outbound_proxies WHERE id=?`, id).
		Scan(&raw.ID, &raw.Name, &raw.URL, &raw.Username, &raw.Password, &enabled, &raw.CreatedAt)
	raw.Enabled = enabled == 1

	var rec cachedProxyRecord
	if errors.Is(err, sql.ErrNoRows) {
		rec.notFound = true
	} else if err != nil {
		return cachedProxyRecord{}, err
	} else {
		rec.raw = raw
		norm := raw
		rec.normErr = normalizeProxyEndpoint(&norm)
		if rec.normErr == nil {
			rec.normalized = norm
			rec.fingerprint = proxyFingerprint(&norm)
		}
	}

	outboundProxyStoreCache.Lock()
	nowGen := proxiesCacheGen.Load()
	if outboundProxyStoreCache.database != db || outboundProxyStoreCache.gen != nowGen {
		outboundProxyStoreCache.database = db
		outboundProxyStoreCache.gen = nowGen
		outboundProxyStoreCache.entries = make(map[int64]cachedProxyRecord, 16)
	}
	if nowGen == gen {
		if len(outboundProxyStoreCache.entries) >= 4096 {
			clear(outboundProxyStoreCache.entries)
		}
		outboundProxyStoreCache.entries[id] = rec
	}
	outboundProxyStoreCache.Unlock()

	if rec.notFound {
		return cachedProxyRecord{}, sql.ErrNoRows
	}
	return rec, nil
}

// ---------- Write-Coalescing Affinity Cache ----------

const maxCachedAffinityEntries = 32768

type cachedSessionAffinity struct {
	notFound   bool
	upstreamID int64
	memExp     int64
	dbExp      int64
}

type keyAffinityLookup struct {
	skey       string
	upstreamID int64
}

type cachedKeyAffinity struct {
	notFound     bool
	credentialID string
	memExp       int64
	dbExp        int64
}

var affinityStoreCache = struct {
	sync.Mutex
	database *sql.DB
	gen      uint64
	sessions map[string]cachedSessionAffinity
	keys     map[keyAffinityLookup]cachedKeyAffinity
}{}

func syncAffinityCacheLocked() {
	gen := affinityCacheGen.Load()
	if affinityStoreCache.database != db || affinityStoreCache.gen != gen {
		affinityStoreCache.database = db
		affinityStoreCache.gen = gen
		affinityStoreCache.sessions = make(map[string]cachedSessionAffinity, 256)
		affinityStoreCache.keys = make(map[keyAffinityLookup]cachedKeyAffinity, 256)
	}
}

func execAffinityDBLocked(query string, args ...any) error {
	before := affinityCacheGen.Load()
	_, err := db.Exec(query, args...)
	after := affinityCacheGen.Load()
	if affinityStoreCache.database == db && affinityStoreCache.gen == before {
		affinityStoreCache.gen = after
	}
	return err
}

func affinitySlideThreshold(ttl time.Duration) int64 {
	sec := int64(ttl / time.Second)
	step := sec / 10
	if step < 30 {
		step = 30
	}
	if step > 300 {
		step = 300
	}
	return step
}
