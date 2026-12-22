package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var db *sql.DB

func openDB(path string) error {
	dsn := "file:" + filepathToSlash(path) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	d, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	// 使用单个写连接，避免并发写入触发 SQLITE_BUSY。
	d.SetMaxOpenConns(1)
	if err := d.Ping(); err != nil {
		return err
	}
	db = d
	return migrate()
}

func filepathToSlash(p string) string {
	out := make([]byte, 0, len(p))
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c == '\\' {
			c = '/'
		}
		out = append(out, c)
	}
	return string(out)
}

func migrate() error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS api_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL DEFAULT '',
  key TEXT NOT NULL UNIQUE,
  quota_usd REAL NOT NULL DEFAULT 0,
  used_usd REAL NOT NULL DEFAULT 0,
  shared_used_usd REAL NOT NULL DEFAULT 0,
  qps REAL NOT NULL DEFAULT 3,
  concurrency INTEGER NOT NULL DEFAULT 5,
  rpm INTEGER NOT NULL DEFAULT 0,
  tpm INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  show_on_home INTEGER NOT NULL DEFAULT 0,
  models TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS upstreams (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT 'openai',
  base_url TEXT NOT NULL DEFAULT '',
  api_key TEXT NOT NULL DEFAULT '',
  api_keys TEXT NOT NULL DEFAULT '[]',
  key_proxy_mode TEXT NOT NULL DEFAULT '',
  priority INTEGER NOT NULL DEFAULT 0,
  weight INTEGER NOT NULL DEFAULT 1,
  models TEXT NOT NULL DEFAULT '',
  model_map TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  proxy_id INTEGER NOT NULL DEFAULT 0,
  header_overrides TEXT NOT NULL DEFAULT '',
  openai_protocol TEXT NOT NULL DEFAULT '',
  opencode_tier TEXT NOT NULL DEFAULT '',
  structured_output TEXT NOT NULL DEFAULT '',
  cooldown_disabled INTEGER NOT NULL DEFAULT 0,
  cooldown_threshold INTEGER NOT NULL DEFAULT 0,
  cooldown_seconds INTEGER NOT NULL DEFAULT 0,
  cooldown_max_seconds INTEGER NOT NULL DEFAULT 0,
  max_concurrency INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS cline_tokens (
  credential_hash TEXT PRIMARY KEY,
  access_token TEXT NOT NULL,
  refresh_token TEXT NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS cliproxy_pools (
  upstream_id INTEGER PRIMARY KEY,
  data_dir TEXT NOT NULL UNIQUE,
  proxy_id INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS cliproxy_account_proxies (
  upstream_id INTEGER NOT NULL,
  name TEXT NOT NULL,
  proxy_id INTEGER NOT NULL DEFAULT -1,
  PRIMARY KEY(upstream_id,name)
);
CREATE TABLE IF NOT EXISTS cliproxy_migrations(
 id TEXT PRIMARY KEY, source_id INTEGER NOT NULL,target_id INTEGER NOT NULL,name TEXT NOT NULL,
 disabled INTEGER NOT NULL,proxy_id INTEGER NOT NULL,phase TEXT NOT NULL,message TEXT NOT NULL DEFAULT '',
 updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS cliproxy_jobs(
 id TEXT PRIMARY KEY,pool_id INTEGER NOT NULL,action TEXT NOT NULL,proxy_id INTEGER NOT NULL DEFAULT -1,
 target_id INTEGER NOT NULL DEFAULT 0,status TEXT NOT NULL,canceled INTEGER NOT NULL DEFAULT 0,
 created_at TEXT NOT NULL,updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_cliproxy_jobs_pool ON cliproxy_jobs(pool_id,created_at);
CREATE TABLE IF NOT EXISTS cliproxy_job_items(
 job_id TEXT NOT NULL,position INTEGER NOT NULL,name TEXT NOT NULL,status TEXT NOT NULL,
 message TEXT NOT NULL DEFAULT '',existing_name TEXT NOT NULL DEFAULT '',confirmed INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(job_id,position)
);
CREATE TABLE IF NOT EXISTS outbound_proxies (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  username TEXT NOT NULL DEFAULT '',
  password TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS call_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key_id INTEGER NOT NULL DEFAULT 0,
  key_name TEXT NOT NULL DEFAULT '',
  upstream_id INTEGER NOT NULL DEFAULT 0,
  upstream_name TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  endpoint TEXT NOT NULL DEFAULT '',
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  status INTEGER NOT NULL DEFAULT 0,
  latency_ms INTEGER NOT NULL DEFAULT 0,
  first_token_ms INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_logs_created ON call_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_logs_key_created ON call_logs(key_id,created_at);
CREATE INDEX IF NOT EXISTS idx_logs_epoch ON call_logs(unixepoch(created_at));
CREATE INDEX IF NOT EXISTS idx_logs_model_epoch ON call_logs(model,unixepoch(created_at) DESC,id DESC,status,prompt_tokens,completion_tokens);
CREATE TABLE IF NOT EXISTS api_key_model_quotas (
  key_id INTEGER NOT NULL,
  model TEXT NOT NULL,
  quota_usd REAL,
  used_usd REAL NOT NULL DEFAULT 0,
  PRIMARY KEY(key_id,model)
);
CREATE TABLE IF NOT EXISTS key_view_sessions (
  token_hash TEXT PRIMARY KEY,
  key_id INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_key_view_expiry ON key_view_sessions(expires_at);
CREATE TABLE IF NOT EXISTS settings (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS announcements (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  title TEXT NOT NULL,
  content TEXT NOT NULL,
  published INTEGER NOT NULL DEFAULT 0,
  pinned INTEGER NOT NULL DEFAULT 0,
  published_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_announcements_public ON announcements(published,pinned DESC,published_at DESC,id DESC);
CREATE TABLE IF NOT EXISTS session_affinity (
  skey TEXT PRIMARY KEY,
  upstream_id INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS thought_signatures (
  call_id TEXT PRIMARY KEY,
  signature TEXT NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_thought_signatures_expiry ON thought_signatures(expires_at);
CREATE TABLE IF NOT EXISTS upstream_key_affinity (
  skey TEXT NOT NULL,
  upstream_id INTEGER NOT NULL,
  credential_id TEXT NOT NULL,
  expires_at INTEGER NOT NULL,
  PRIMARY KEY(skey, upstream_id)
);
CREATE INDEX IF NOT EXISTS idx_upstream_key_affinity_expiry ON upstream_key_affinity(expires_at);
CREATE TABLE IF NOT EXISTS opencode_sessions (
  scope TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_opencode_sessions_expiry ON opencode_sessions(expires_at);
-- call_log_daily 汇总已被清理的调用明细（按北京日期 + 模型），累计用量
-- （调用次数、Token）只增不减；其中 cost_usd 仅统计成功调用的费用，
-- 与后台用量图表的口径一致。
CREATE TABLE IF NOT EXISTS call_log_daily (
  day TEXT NOT NULL,
  model TEXT NOT NULL,
  calls INTEGER NOT NULL DEFAULT 0,
  successes INTEGER NOT NULL DEFAULT 0,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  last_at TEXT NOT NULL DEFAULT '',
  last_status INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(day, model)
);
CREATE INDEX IF NOT EXISTS idx_log_daily_day ON call_log_daily(day);
CREATE TABLE IF NOT EXISTS xauth_users (
  sub TEXT PRIMARY KEY,
  email TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  key_id INTEGER NOT NULL DEFAULT 0,
  gift_claimed INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL DEFAULT '',
  last_login_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_xauth_users_key ON xauth_users(key_id);
CREATE TABLE IF NOT EXISTS xauth_user_sessions (
  token_hash TEXT PRIMARY KEY,
  sub TEXT NOT NULL,
  key_id INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_xauth_sessions_expiry ON xauth_user_sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_xauth_sessions_key ON xauth_user_sessions(key_id);
CREATE TABLE IF NOT EXISTS call_log_key_daily (
  day TEXT NOT NULL,
  key_id INTEGER NOT NULL,
  model TEXT NOT NULL,
  calls INTEGER NOT NULL DEFAULT 0,
  successes INTEGER NOT NULL DEFAULT 0,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  last_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(day, key_id, model)
);
CREATE INDEX IF NOT EXISTS idx_log_key_daily ON call_log_key_daily(key_id, day);
`)
	if err != nil {
		return err
	}
	// Keep legacy visibility columns for database compatibility; telemetry is now site-wide.
	rows, err := db.Query(`PRAGMA table_info(api_keys)`)
	if err != nil {
		return err
	}
	hasHome, hasModels, hasSharedUsed, hasRPM, hasTPM := false, false, false, false, false
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "show_on_home" {
			hasHome = true
		}
		if name == "models" {
			hasModels = true
		}
		if name == "shared_used_usd" {
			hasSharedUsed = true
		}
		if name == "rpm" {
			hasRPM = true
		}
		if name == "tpm" {
			hasTPM = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !hasHome {
		_, err = db.Exec(`ALTER TABLE api_keys ADD COLUMN show_on_home INTEGER NOT NULL DEFAULT 0`)
	}
	if err != nil {
		return err
	}
	// An empty allowlist denies model access until an administrator binds models.
	if !hasModels {
		if _, err = db.Exec(`ALTER TABLE api_keys ADD COLUMN models TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !hasRPM {
		if _, err = db.Exec(`ALTER TABLE api_keys ADD COLUMN rpm INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !hasTPM {
		if _, err = db.Exec(`ALTER TABLE api_keys ADD COLUMN tpm INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !hasSharedUsed {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`ALTER TABLE api_keys ADD COLUMN shared_used_usd REAL NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		// Before independent budgets existed, all historical spending was shared.
		if _, err := tx.Exec(`UPDATE api_keys SET shared_used_usd=used_usd`); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	rows, err = db.Query(`SELECT name FROM pragma_table_info('upstreams') WHERE name='proxy_id'`)
	if err != nil {
		return err
	}
	hasProxy := rows.Next()
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !hasProxy {
		_, err = db.Exec(`ALTER TABLE upstreams ADD COLUMN proxy_id INTEGER NOT NULL DEFAULT 0`)
	}
	if err != nil {
		return err
	}
	rows, err = db.Query(`SELECT name FROM pragma_table_info('upstreams') WHERE name='header_overrides'`)
	if err != nil {
		return err
	}
	hasHeaders := rows.Next()
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !hasHeaders {
		if _, err = db.Exec(`ALTER TABLE upstreams ADD COLUMN header_overrides TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	rows, err = db.Query(`SELECT name FROM pragma_table_info('upstreams') WHERE name='openai_protocol'`)
	if err != nil {
		return err
	}
	hasProtocol := rows.Next()
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !hasProtocol {
		if _, err = db.Exec(`ALTER TABLE upstreams ADD COLUMN openai_protocol TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	rows, err = db.Query(`SELECT name FROM pragma_table_info('upstreams') WHERE name='structured_output'`)
	if err != nil {
		return err
	}
	hasStructuredOutput := rows.Next()
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !hasStructuredOutput {
		if _, err = db.Exec(`ALTER TABLE upstreams ADD COLUMN structured_output TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	var hasOpenCodeTier int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('upstreams') WHERE name='opencode_tier'`).Scan(&hasOpenCodeTier); err != nil {
		return err
	}
	if hasOpenCodeTier == 0 {
		if _, err := db.Exec(`ALTER TABLE upstreams ADD COLUMN opencode_tier TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	var hasPriority int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('upstreams') WHERE name='priority'`).Scan(&hasPriority); err != nil {
		return err
	}
	if hasPriority == 0 {
		// Existing channels keep the old behavior: every row joins priority 0.
		if _, err := db.Exec(`ALTER TABLE upstreams ADD COLUMN priority INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"api_keys", "TEXT NOT NULL DEFAULT '[]'"},
		{"key_proxy_mode", "TEXT NOT NULL DEFAULT ''"},
		{"cooldown_disabled", "INTEGER NOT NULL DEFAULT 0"},
		{"cooldown_threshold", "INTEGER NOT NULL DEFAULT 0"},
		{"cooldown_seconds", "INTEGER NOT NULL DEFAULT 0"},
		{"cooldown_max_seconds", "INTEGER NOT NULL DEFAULT 0"},
		{"max_concurrency", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var exists int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('upstreams') WHERE name=?`, column.name).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := db.Exec(`ALTER TABLE upstreams ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
				return err
			}
		}
	}
	if err := migrateBillingLogSchema(); err != nil {
		return err
	}
	if err := migrateProxyNames(); err != nil {
		return err
	}
	if err := migrateSpeedLogSchema(); err != nil {
		return err
	}
	var hasTrace int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('call_logs') WHERE name='trace_id'`).Scan(&hasTrace); err != nil {
		return err
	}
	if hasTrace == 0 {
		if _, err := db.Exec(`ALTER TABLE call_logs ADD COLUMN trace_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if err := migrateRequestClientSchema(); err != nil {
		return err
	}
	if err := migrateAgentKeySchema(); err != nil {
		return err
	}
	if err := migrateAgentPurgeSchema(); err != nil {
		return err
	}
	if err := migrateRequestRedactionSchema(); err != nil {
		return err
	}
	if err := disableRemovedDecisionUpstreams(); err != nil {
		return err
	}
	return migrateTimestampsToBeijing()
}

// ---------- models ----------

type XAuthKeyUser struct {
	Sub         string `json:"sub"`
	Email       string `json:"email"`
	Name        string `json:"name"`
	LastLoginAt string `json:"last_login_at"`
}

type ApiKey struct {
	ID            int64                 `json:"id"`
	Name          string                `json:"name"`
	Key           string                `json:"key"`
	QuotaUSD      float64               `json:"quota_usd"`
	UsedUSD       float64               `json:"used_usd"`
	SharedUsedUSD float64               `json:"shared_used_usd"`
	QPS           float64               `json:"qps"`
	Concurrency   int                   `json:"concurrency"`
	RPM           int                   `json:"rpm"`
	TPM           int                   `json:"tpm"`
	Enabled       bool                  `json:"enabled"`
	ShowOnHome    bool                  `json:"-"`
	Models        string                `json:"models"` // comma-separated client model IDs; empty denies access
	ModelQuotas   map[string]ModelQuota `json:"model_quotas"`
	Note          string                `json:"note"`
	CreatedAt     string                `json:"created_at"`
	XAuthUser     *XAuthKeyUser         `json:"xauth_user,omitempty"`
}

type Upstream struct {
	config                 *upstreamConfig // Immutable parsed runtime configuration; never exposed by APIs.
	selectedKeyConcurrency int
	selectedKeyID          string
	ID                     int64                `json:"id"`
	Name                   string               `json:"name"`
	Type                   string               `json:"type"` // provider: openai | cliproxy | opencode-free | opencode (legacy) | cline | anthropic | gemini
	BaseURL                string               `json:"base_url"`
	APIKey                 string               `json:"api_key"`
	APIKeys                []UpstreamCredential `json:"api_keys,omitempty"`
	KeyProxyMode           string               `json:"key_proxy_mode"`
	Priority               int                  `json:"priority"` // Lower is preferred; only the smallest available tier receives new traffic.
	Weight                 int                  `json:"weight"`
	Models                 string               `json:"models"`
	ModelMap               string               `json:"model_map"`
	Enabled                bool                 `json:"enabled"`
	ProxyID                int64                `json:"proxy_id"`
	PoolProxyID            int64                `json:"pool_proxy_id,omitempty"` // CLIProxy pool default; never used on the loopback hop.
	HeaderOverrides        string               `json:"header_overrides"`
	OpenAIProtocol         string               `json:"openai_protocol"`   // OpenAI: auto/chat/responses; OpenCode: auto/chat/responses/anthropic
	OpenCodeTier           string               `json:"opencode_tier"`     // zen/go; empty infers the tier from BaseURL for older channels
	StructuredOutput       string               `json:"structured_output"` // empty/json_schema, json_object compatibility, disabled; converted requests only
	CooldownDisabled       bool                 `json:"cooldown_disabled"`
	CooldownThreshold      int                  `json:"cooldown_threshold"`
	CooldownSeconds        int                  `json:"cooldown_seconds"`
	CooldownMaxSeconds     int                  `json:"cooldown_max_seconds"`
	MaxConcurrency         int                  `json:"max_concurrency"`
	CreatedAt              string               `json:"created_at"`
}

type CallLog struct {
	Client           requestClientIdentity `json:"client"`
	ClientIP         string                `json:"client_ip"`
	ID               int64                 `json:"id"`
	KeyID            int64                 `json:"key_id"`
	KeyName          string                `json:"key_name"`
	UpstreamID       int64                 `json:"upstream_id"`
	UpstreamName     string                `json:"upstream_name"`
	Model            string                `json:"model"`
	Endpoint         string                `json:"endpoint"`
	PromptTokens     int                   `json:"prompt_tokens"`
	CompletionTokens int                   `json:"completion_tokens"`
	CostUSD          float64               `json:"cost_usd"`
	Billing          *billingDetails       `json:"billing,omitempty"`
	Status           int                   `json:"status"`
	LatencyMS        int64                 `json:"latency_ms"`
	FirstTokenMS     int64                 `json:"first_token_ms"`
	DurationMS       int64                 `json:"duration_ms"`
	Error            string                `json:"error"`
	CreatedAt        string                `json:"created_at"`
	TraceID          string                `json:"trace_id,omitempty"`
}

func nowStr() string { return beijingNow().Format(time.RFC3339) }

func migrateTimestampsToBeijing() error {
	const migrationKey = "migration_timestamps_beijing_v1"
	var applied string
	err := db.QueryRow(`SELECT v FROM settings WHERE k=?`, migrationKey).Scan(&applied)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"api_keys", "upstreams", "outbound_proxies", "call_logs"} {
		query := `UPDATE ` + table + `
			SET created_at=strftime('%Y-%m-%dT%H:%M:%f+08:00',created_at,'+8 hours')
			WHERE created_at<>'' AND substr(created_at,-6)<> '+08:00'
			AND julianday(created_at) IS NOT NULL`
		if _, err := tx.Exec(query); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO settings(k,v) VALUES(?,?)`, migrationKey, "1"); err != nil {
		return err
	}
	return tx.Commit()
}

// 早期版本允许保存没有名称的代理，上游里选择时只能看到 IP，无法区分。
// 为存量记录补一个默认名称，已有的名称保持不变。
func migrateProxyNames() error {
	rows, err := db.Query(`SELECT id,trim(name),url FROM outbound_proxies ORDER BY id`)
	if err != nil {
		return err
	}
	type unnamedProxy struct {
		id  int64
		url string
	}
	var missing []unnamedProxy
	taken := make(map[string]bool)
	for rows.Next() {
		var item unnamedProxy
		var name string
		if err := rows.Scan(&item.id, &name, &item.url); err != nil {
			rows.Close()
			return err
		}
		if name == "" {
			missing = append(missing, item)
		} else {
			taken[name] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(missing) == 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range missing {
		if _, err := tx.Exec(`UPDATE outbound_proxies SET name=? WHERE id=?`, defaultProxyName(item.url, item.id, taken), item.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// 默认名称取地址中的主机名（不含端口以外的认证信息），重名时追加 ID。
func defaultProxyName(endpoint string, id int64, taken map[string]bool) string {
	name := ""
	if u, err := url.Parse(strings.TrimSpace(endpoint)); err == nil {
		name = u.Host // 主机:端口，不含用户名和密码
	}
	if name == "" {
		name = fmt.Sprintf("代理 #%d", id)
	}
	if taken[name] {
		name = fmt.Sprintf("%s #%d", name, id)
	}
	taken[name] = true
	return name
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------- api_keys ----------

func dbLoadXAuthUser(tx *sql.Tx, ak *ApiKey) error {
	if ak == nil || ak.ID <= 0 {
		return nil
	}
	var u XAuthKeyUser
	err := tx.QueryRow(`SELECT sub,email,name,last_login_at FROM xauth_users WHERE key_id=? LIMIT 1`, ak.ID).Scan(&u.Sub, &u.Email, &u.Name, &u.LastLoginAt)
	if errors.Is(err, sql.ErrNoRows) {
		ak.XAuthUser = nil
		return nil
	}
	if err != nil {
		return err
	}
	ak.XAuthUser = &u
	return nil
}

func dbGetKeyByKey(key string) (*ApiKey, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row := tx.QueryRow(`SELECT id,name,key,quota_usd,used_usd,qps,concurrency,rpm,tpm,enabled,note,created_at,show_on_home,models,shared_used_usd
		FROM api_keys WHERE key=?`, key)
	ak := &ApiKey{}
	var enabled, home int
	if err := row.Scan(&ak.ID, &ak.Name, &ak.Key, &ak.QuotaUSD, &ak.UsedUSD, &ak.QPS,
		&ak.Concurrency, &ak.RPM, &ak.TPM, &enabled, &ak.Note, &ak.CreatedAt, &home, &ak.Models, &ak.SharedUsedUSD); err != nil {
		return nil, err
	}
	ak.Enabled = enabled == 1
	ak.ShowOnHome = home == 1
	if err := dbLoadModelQuotas(tx, ak); err != nil {
		return nil, err
	}
	if err := dbLoadXAuthUser(tx, ak); err != nil {
		return nil, err
	}
	return ak, tx.Commit()
}

func dbGetKeyByID(id int64) (*ApiKey, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	row := tx.QueryRow(`SELECT id,name,key,quota_usd,used_usd,qps,concurrency,rpm,tpm,enabled,note,created_at,show_on_home,models,shared_used_usd
		FROM api_keys WHERE id=?`, id)
	ak := &ApiKey{}
	var enabled, home int
	if err := row.Scan(&ak.ID, &ak.Name, &ak.Key, &ak.QuotaUSD, &ak.UsedUSD, &ak.QPS,
		&ak.Concurrency, &ak.RPM, &ak.TPM, &enabled, &ak.Note, &ak.CreatedAt, &home, &ak.Models, &ak.SharedUsedUSD); err != nil {
		return nil, err
	}
	ak.Enabled = enabled == 1
	ak.ShowOnHome = home == 1
	if err := dbLoadModelQuotas(tx, ak); err != nil {
		return nil, err
	}
	if err := dbLoadXAuthUser(tx, ak); err != nil {
		return nil, err
	}
	return ak, tx.Commit()
}

func dbListKeys() ([]ApiKey, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id,name,key,quota_usd,used_usd,qps,concurrency,rpm,tpm,enabled,note,created_at,show_on_home,models,shared_used_usd
		FROM api_keys ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApiKey
	for rows.Next() {
		var ak ApiKey
		var enabled, home int
		if err := rows.Scan(&ak.ID, &ak.Name, &ak.Key, &ak.QuotaUSD, &ak.UsedUSD, &ak.QPS,
			&ak.Concurrency, &ak.RPM, &ak.TPM, &enabled, &ak.Note, &ak.CreatedAt, &home, &ak.Models, &ak.SharedUsedUSD); err != nil {
			return nil, err
		}
		ak.Enabled = enabled == 1
		ak.ShowOnHome = home == 1
		out = append(out, ak)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range out {
		if err := dbLoadModelQuotas(tx, &out[i]); err != nil {
			return nil, err
		}
		if err := dbLoadXAuthUser(tx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}

func dbInsertKey(ak *ApiKey) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Imported keys without independent budgets retain their existing shared spend.
	if len(ak.ModelQuotas) == 0 && ak.SharedUsedUSD == 0 {
		ak.SharedUsedUSD = ak.UsedUSD
	}
	res, err := tx.Exec(`INSERT INTO api_keys(name,key,quota_usd,used_usd,qps,concurrency,rpm,tpm,enabled,note,created_at,show_on_home,models,shared_used_usd)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ak.Name, ak.Key, ak.QuotaUSD, ak.UsedUSD, ak.QPS, ak.Concurrency, ak.RPM, ak.TPM, boolToInt(ak.Enabled), ak.Note, nowStr(), boolToInt(ak.ShowOnHome), ak.Models, ak.SharedUsedUSD)
	if err != nil {
		return err
	}
	ak.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	if err := dbSaveModelQuotas(tx, ak); err != nil {
		return err
	}
	return tx.Commit()
}

func dbUpdateKey(ak *ApiKey) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE api_keys SET name=?,quota_usd=?,qps=?,concurrency=?,rpm=?,tpm=?,enabled=?,note=?,show_on_home=?,models=? WHERE id=?`,
		ak.Name, ak.QuotaUSD, ak.QPS, ak.Concurrency, ak.RPM, ak.TPM, boolToInt(ak.Enabled), ak.Note, boolToInt(ak.ShowOnHome), ak.Models, ak.ID)
	if err != nil {
		return err
	}
	if err := dbSaveModelQuotas(tx, ak); err != nil {
		return err
	}
	if !ak.Enabled {
		if _, err := tx.Exec(`DELETE FROM key_view_sessions WHERE key_id=?`, ak.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM xauth_user_sessions WHERE key_id=?`, ak.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func dbDeleteKey(id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM key_view_sessions WHERE key_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM xauth_user_sessions WHERE key_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM api_key_model_quotas WHERE key_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM api_keys WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func dbRefreshKey(id int64) (*ApiKey, error) {
	newKey := "sk-" + randHex(24)
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE api_keys SET key=? WHERE id=?`, newKey, id)
	if err != nil {
		return nil, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return nil, sql.ErrNoRows
	}
	if _, err := tx.Exec(`DELETE FROM key_view_sessions WHERE key_id=?`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return dbGetKeyByID(id)
}

func dbAddUsedUSD(keyID int64, cost float64) error {
	return dbChargeKey(keyID, "", cost, false)
}

// ---------- upstreams ----------

func dbGetUpstream(id int64) (*Upstream, error) {
	row := db.QueryRow(`SELECT id,name,type,base_url,api_key,priority,weight,models,model_map,enabled,created_at,proxy_id,header_overrides,openai_protocol,structured_output,opencode_tier,api_keys,key_proxy_mode,cooldown_disabled,cooldown_threshold,cooldown_seconds,cooldown_max_seconds,max_concurrency
		FROM upstreams WHERE id=?`, id)
	u := &Upstream{}
	var enabled, cooldownDisabled int
	var keys string
	if err := row.Scan(&u.ID, &u.Name, &u.Type, &u.BaseURL, &u.APIKey, &u.Priority, &u.Weight,
		&u.Models, &u.ModelMap, &enabled, &u.CreatedAt, &u.ProxyID, &u.HeaderOverrides, &u.OpenAIProtocol, &u.StructuredOutput, &u.OpenCodeTier, &keys, &u.KeyProxyMode, &cooldownDisabled, &u.CooldownThreshold, &u.CooldownSeconds, &u.CooldownMaxSeconds, &u.MaxConcurrency); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(keys), &u.APIKeys); err != nil {
		return nil, fmt.Errorf("invalid upstream credentials: %w", err)
	}
	u.Enabled = enabled == 1
	u.CooldownDisabled = cooldownDisabled == 1
	return u, nil
}

func dbListUpstreams() ([]Upstream, error) {
	rows, err := db.Query(`SELECT id,name,type,base_url,api_key,priority,weight,models,model_map,enabled,created_at,proxy_id,header_overrides,openai_protocol,structured_output,opencode_tier,api_keys,key_proxy_mode,cooldown_disabled,cooldown_threshold,cooldown_seconds,cooldown_max_seconds,max_concurrency
		FROM upstreams ORDER BY priority,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Upstream
	for rows.Next() {
		var u Upstream
		var enabled, cooldownDisabled int
		var keys string
		if err := rows.Scan(&u.ID, &u.Name, &u.Type, &u.BaseURL, &u.APIKey, &u.Priority, &u.Weight,
			&u.Models, &u.ModelMap, &enabled, &u.CreatedAt, &u.ProxyID, &u.HeaderOverrides, &u.OpenAIProtocol, &u.StructuredOutput, &u.OpenCodeTier, &keys, &u.KeyProxyMode, &cooldownDisabled, &u.CooldownThreshold, &u.CooldownSeconds, &u.CooldownMaxSeconds, &u.MaxConcurrency); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(keys), &u.APIKeys); err != nil {
			return nil, fmt.Errorf("invalid upstream credentials: %w", err)
		}
		u.Enabled = enabled == 1
		u.CooldownDisabled = cooldownDisabled == 1
		out = append(out, u)
	}
	return out, rows.Err()
}

func dbInsertUpstream(u *Upstream) error {
	if err := u.normalizeAPIKeys(nil); err != nil {
		return err
	}
	if err := u.normalizeOpenCodeFree(); err != nil {
		return err
	}
	keys, err := json.Marshal(u.APIKeys)
	if err != nil {
		return err
	}
	if u.APIKeys == nil {
		keys = []byte("[]")
	}
	res, err := db.Exec(`INSERT INTO upstreams(name,type,base_url,api_key,priority,weight,models,model_map,enabled,created_at,proxy_id,header_overrides,openai_protocol,structured_output,opencode_tier,api_keys,key_proxy_mode,cooldown_disabled,cooldown_threshold,cooldown_seconds,cooldown_max_seconds,max_concurrency)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		u.Name, u.Type, u.BaseURL, u.APIKey, u.Priority, u.Weight, u.Models, u.ModelMap, boolToInt(u.Enabled), nowStr(), u.ProxyID, u.HeaderOverrides, u.OpenAIProtocol, u.StructuredOutput, u.OpenCodeTier, string(keys), u.KeyProxyMode, boolToInt(u.CooldownDisabled), u.CooldownThreshold, u.CooldownSeconds, u.CooldownMaxSeconds, u.MaxConcurrency)
	if err == nil {
		u.ID, _ = res.LastInsertId()
		invalidateRoutingSnapshot()
		invalidatePublicOverviews()
	}
	return err
}

func dbUpdateUpstream(u *Upstream) error {
	if err := u.normalizeAPIKeys(nil); err != nil {
		return err
	}
	if err := u.normalizeOpenCodeFree(); err != nil {
		return err
	}
	keys, err := json.Marshal(u.APIKeys)
	if err != nil {
		return err
	}
	if u.APIKeys == nil {
		keys = []byte("[]")
	}
	_, err = db.Exec(`UPDATE upstreams SET name=?,type=?,base_url=?,api_key=?,priority=?,weight=?,models=?,model_map=?,enabled=?,proxy_id=?,header_overrides=?,openai_protocol=?,structured_output=?,opencode_tier=?,api_keys=?,key_proxy_mode=?,cooldown_disabled=?,cooldown_threshold=?,cooldown_seconds=?,cooldown_max_seconds=?,max_concurrency=? WHERE id=?`,
		u.Name, u.Type, u.BaseURL, u.APIKey, u.Priority, u.Weight, u.Models, u.ModelMap, boolToInt(u.Enabled), u.ProxyID, u.HeaderOverrides, u.OpenAIProtocol, u.StructuredOutput, u.OpenCodeTier, string(keys), u.KeyProxyMode, boolToInt(u.CooldownDisabled), u.CooldownThreshold, u.CooldownSeconds, u.CooldownMaxSeconds, u.MaxConcurrency, u.ID)
	if err == nil {
		// A replaced OpenCode credential must not inherit the row's previous
		// connection failure. Its credential-scoped rate cooldown is independent.
		if u.isOpenCode() {
			healthMarkSuccess(u.ID)
		}
		if u.CooldownDisabled {
			u.clearCooldowns()
		}
		invalidateRoutingSnapshot()
		invalidatePublicOverviews()
	}
	return err
}

func dbDeleteUpstream(id int64) error {
	_, err := db.Exec(`DELETE FROM upstream_key_affinity WHERE upstream_id=?`, id)
	if err != nil {
		return err
	}
	_, err = db.Exec(`DELETE FROM upstreams WHERE id=?`, id)
	if err == nil {
		invalidateRoutingSnapshot()
		invalidatePublicOverviews()
	}
	return err
}

// ---------- logs ----------

func dbInsertLog(l *CallLog) error {
	return insertCallLog(db, l)
}

type logExecutor interface {
	Exec(string, ...any) (sql.Result, error)
}

func insertCallLog(executor logExecutor, l *CallLog) error {
	ip := parseCleanIP(l.ClientIP)
	if ip == "" {
		ip = parseCleanIP(l.Client.IP)
	}
	l.ClientIP = ip
	l.Client.IP = ip
	l.Client = normalizeRequestClient(l.Client)
	clientJSON, err := json.Marshal(l.Client)
	if err != nil {
		return err
	}
	billingJSON := ""
	if l.Billing != nil {
		encoded, err := json.Marshal(l.Billing)
		if err != nil {
			return err
		}
		billingJSON = string(encoded)
	}
	_, err = executor.Exec(`INSERT INTO call_logs(key_id,key_name,upstream_id,upstream_name,model,endpoint,
		prompt_tokens,completion_tokens,cost_usd,status,latency_ms,first_token_ms,duration_ms,error,created_at,billing_json,trace_id,client_id,client_json,client_ip)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		l.KeyID, l.KeyName, l.UpstreamID, l.UpstreamName, l.Model, l.Endpoint,
		l.PromptTokens, l.CompletionTokens, l.CostUSD, l.Status, l.LatencyMS, l.FirstTokenMS, l.DurationMS, l.Error, nowStr(), billingJSON, l.TraceID, l.Client.ID, string(clientJSON), l.ClientIP)
	return err
}

func dbListLogs(limit, offset int) ([]CallLog, error) {
	rows, err := db.Query(`SELECT id,key_id,key_name,upstream_id,upstream_name,model,endpoint,
		prompt_tokens,completion_tokens,cost_usd,status,latency_ms,first_token_ms,duration_ms,error,created_at,billing_json,trace_id,client_id,client_json,client_ip
		FROM call_logs ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CallLog
	for rows.Next() {
		l, err := scanQueriedLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func dbCountLogs() (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM call_logs`).Scan(&n)
	return n, err
}

// ---------- settings ----------

func settingsGet(k string) (string, error) {
	var v string
	err := db.QueryRow(`SELECT v FROM settings WHERE k=?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func settingsSet(k, v string) error {
	_, err := db.Exec(`INSERT INTO settings(k,v) VALUES(?,?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}

// ---------- runtime settings cache ----------

type Price struct {
	In             float64  `json:"in"`  // USD / 1M prompt tokens
	Out            float64  `json:"out"` // USD / 1M completion tokens
	CacheRead      *float64 `json:"cache_read,omitempty"`
	CacheWrite     *float64 `json:"cache_write,omitempty"`
	CacheWrite1h   *float64 `json:"cache_write_1h,omitempty"`
	Reasoning      *float64 `json:"reasoning,omitempty"`
	InAudio        *float64 `json:"in_audio,omitempty"`
	OutAudio       *float64 `json:"out_audio,omitempty"`
	CacheReadAudio *float64 `json:"cache_read_audio,omitempty"`
}

func (price *Price) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return fmt.Errorf("model price must be an object")
	}
	type plainPrice Price
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*plainPrice)(price)); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, field := range []string{"in", "out"} {
		if len(fields[field]) == 0 || bytes.Equal(bytes.TrimSpace(fields[field]), []byte("null")) {
			return fmt.Errorf("model price requires numeric %s", field)
		}
	}
	return nil
}

type AppSettings struct {
	AffinityTTLMin    int    `json:"affinity_ttl_min"`
	Retry             int    `json:"retry"`
	InjectStreamUsage bool   `json:"inject_stream_usage"`
	SiteTitle         string `json:"site_title"` // 空字符串表示使用内置名称
	// 调用明细保留天数：仅接受预设值 0（永久保留）/7（默认）/30/90/180/365，
	// 超期的调用详情会先汇总进 call_log_daily 再删除，累计 Token、调用次数与费用不受影响。
	LogRetentionDays   int              `json:"log_retention_days"`
	Pricing            map[string]Price `json:"pricing"` // 手动覆盖 + default；其余模型走官方定价
	AutoPricingEnabled bool             `json:"auto_pricing_enabled"`
	AutoPricingURL     string           `json:"auto_pricing_url"`

	// XAuth OIDC 登录与新用户默认配额
	XAuthEnabled            bool                  `json:"xauth_enabled"`
	XAuthIssuer             string                `json:"xauth_issuer"`
	XAuthClientID           string                `json:"xauth_client_id"`
	XAuthClientSecret       string                `json:"-"`
	XAuthDefaultQuotaUSD    float64               `json:"xauth_default_quota_usd"`
	XAuthDefaultQPS         float64               `json:"xauth_default_qps"`
	XAuthDefaultConcurrency int                   `json:"xauth_default_concurrency"`
	XAuthDefaultModels      string                `json:"xauth_default_models"`
	XAuthDefaultModelQuotas map[string]ModelQuota `json:"xauth_default_model_quotas"`
}

var defaultManualPricing = map[string]Price{
	"default": {In: 0, Out: 0},
}

var (
	settingsMu    sync.RWMutex
	settingsCache = AppSettings{
		AffinityTTLMin: 30, Retry: 2, InjectStreamUsage: true,
		LogRetentionDays:        defaultLogRetentionDays,
		Pricing:                 defaultManualPricing,
		AutoPricingEnabled:      true,
		AutoPricingURL:          defaultAutoPricingURL,
		XAuthDefaultQuotaUSD:    5,
		XAuthDefaultQPS:         3,
		XAuthDefaultConcurrency: 5,
		XAuthDefaultModelQuotas: map[string]ModelQuota{},
	}
)

func loadSettingsCache() error {
	if v, err := settingsGet("affinity_ttl_min"); err == nil && v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			settingsCache.AffinityTTLMin = n
		}
	}
	if v, err := settingsGet("retry"); err == nil && v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n >= 0 {
			settingsCache.Retry = n
		}
	}
	if v, err := settingsGet("inject_stream_usage"); err == nil && v != "" {
		settingsCache.InjectStreamUsage = v == "1"
	}
	if v, err := settingsGet("pricing"); err == nil && v != "" {
		var p map[string]Price
		if json.Unmarshal([]byte(v), &p) == nil && len(p) > 0 {
			settingsCache.Pricing = p
		}
	}
	if v, err := settingsGet("auto_pricing_enabled"); err == nil && v != "" {
		settingsCache.AutoPricingEnabled = v == "1"
	}
	if v, err := settingsGet("auto_pricing_url"); err == nil && v != "" {
		settingsCache.AutoPricingURL = v
	}
	if v, err := settingsGet("log_retention_days"); err == nil && v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && validLogRetentionDays(n) {
			settingsCache.LogRetentionDays = n
		}
	}
	if v, err := settingsGet("site_title"); err == nil {
		if title, err := normalizeSiteTitle(v); err == nil {
			settingsCache.SiteTitle = title
		}
	}
	if v, err := settingsGet("xauth_enabled"); err == nil && v != "" {
		settingsCache.XAuthEnabled = v == "1"
	}
	if v, err := settingsGet("xauth_issuer"); err == nil {
		settingsCache.XAuthIssuer = strings.TrimSpace(v)
	}
	if v, err := settingsGet("xauth_client_id"); err == nil {
		settingsCache.XAuthClientID = strings.TrimSpace(v)
	}
	if v, err := settingsGet("xauth_client_secret"); err == nil {
		settingsCache.XAuthClientSecret = v
	}
	if v, err := settingsGet("xauth_default_quota_usd"); err == nil && v != "" {
		var q float64
		if _, err := fmt.Sscanf(v, "%f", &q); err == nil && validQuota(q) {
			settingsCache.XAuthDefaultQuotaUSD = q
		}
	}
	if v, err := settingsGet("xauth_default_qps"); err == nil && v != "" {
		var q float64
		if _, err := fmt.Sscanf(v, "%f", &q); err == nil && q > 0 {
			settingsCache.XAuthDefaultQPS = q
		}
	}
	if v, err := settingsGet("xauth_default_concurrency"); err == nil && v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			settingsCache.XAuthDefaultConcurrency = n
		}
	}
	if v, err := settingsGet("xauth_default_models"); err == nil {
		settingsCache.XAuthDefaultModels = normalizeKeyModels(v)
	}
	if v, err := settingsGet("xauth_default_model_quotas"); err == nil && v != "" {
		var mq map[string]ModelQuota
		if json.Unmarshal([]byte(v), &mq) == nil && mq != nil {
			settingsCache.XAuthDefaultModelQuotas = mq
		}
	}

	return nil
}

func persistSettings(s AppSettings) error {
	if s.XAuthDefaultModelQuotas == nil {
		s.XAuthDefaultModelQuotas = map[string]ModelQuota{}
	}
	settingsMu.Lock()
	settingsCache = s
	settingsMu.Unlock()
	if err := settingsSet("affinity_ttl_min", fmt.Sprintf("%d", s.AffinityTTLMin)); err != nil {
		return err
	}
	if err := settingsSet("retry", fmt.Sprintf("%d", s.Retry)); err != nil {
		return err
	}
	v := "0"
	if s.InjectStreamUsage {
		v = "1"
	}
	if err := settingsSet("inject_stream_usage", v); err != nil {
		return err
	}
	av := "0"
	if s.AutoPricingEnabled {
		av = "1"
	}
	if err := settingsSet("auto_pricing_enabled", av); err != nil {
		return err
	}
	if err := settingsSet("auto_pricing_url", s.AutoPricingURL); err != nil {
		return err
	}
	if err := settingsSet("log_retention_days", fmt.Sprintf("%d", s.LogRetentionDays)); err != nil {
		return err
	}
	if err := settingsSet("site_title", s.SiteTitle); err != nil {
		return err
	}
	xv := "0"
	if s.XAuthEnabled {
		xv = "1"
	}
	if err := settingsSet("xauth_enabled", xv); err != nil {
		return err
	}
	if err := settingsSet("xauth_issuer", s.XAuthIssuer); err != nil {
		return err
	}
	if err := settingsSet("xauth_client_id", s.XAuthClientID); err != nil {
		return err
	}
	if err := settingsSet("xauth_client_secret", s.XAuthClientSecret); err != nil {
		return err
	}
	if err := settingsSet("xauth_default_quota_usd", fmt.Sprintf("%v", s.XAuthDefaultQuotaUSD)); err != nil {
		return err
	}
	if err := settingsSet("xauth_default_qps", fmt.Sprintf("%v", s.XAuthDefaultQPS)); err != nil {
		return err
	}
	if err := settingsSet("xauth_default_concurrency", fmt.Sprintf("%d", s.XAuthDefaultConcurrency)); err != nil {
		return err
	}
	if err := settingsSet("xauth_default_models", normalizeKeyModels(s.XAuthDefaultModels)); err != nil {
		return err
	}
	mqb, _ := json.Marshal(s.XAuthDefaultModelQuotas)
	if err := settingsSet("xauth_default_model_quotas", string(mqb)); err != nil {
		return err
	}

	b, _ := json.Marshal(s.Pricing)
	return settingsSet("pricing", string(b))
}

func getSettings() AppSettings {
	settingsMu.RLock()
	defer settingsMu.RUnlock()
	return settingsCache
}

// ---------- random ----------

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
