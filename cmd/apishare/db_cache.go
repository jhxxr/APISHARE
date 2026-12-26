package main

import (
	"database/sql"
	"runtime"
	"sync"
	"sync/atomic"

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
