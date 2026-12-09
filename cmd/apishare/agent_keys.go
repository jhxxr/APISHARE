package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

const (
	agentKeyMaxCount     = 100
	agentKeyMaxNameRunes = 100
	agentKeyMaxBodyBytes = 4096
	agentKeyTokenPrefix  = "apim-"
	agentKeyTokenLength  = 48 // Prefix plus 32 random bytes encoded with raw base64url.
)

// New administrator scopes are opt-in. Persisted keys retain their exact scope
// list; neither reads nor migrations implicitly grant administrator authority.
var agentKeyScopeOrder = []string{"ops:read", "logs:read", "probe:run", "upstream:recover", "upstreams:read", "upstreams:write", "keys:read", "keys:write"}
var errAgentKeyLimit = errors.New("agent key limit reached")

// AgentManagementKey is safe to serialize and to place in request context. It
// intentionally contains neither the plaintext credential nor its digest.
type AgentManagementKey struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Scopes     []string `json:"scopes"`
	Enabled    bool     `json:"enabled"`
	CreatedAt  string   `json:"created_at"`
	LastUsedAt string   `json:"last_used_at"`
}

func (key AgentManagementKey) HasScope(scope string) bool {
	for _, candidate := range key.Scopes {
		if candidate == scope {
			return true
		}
	}
	return false
}

func migrateAgentKeySchema() error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS agent_management_keys (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 token_hash TEXT NOT NULL UNIQUE,
 prefix TEXT NOT NULL,
 scopes TEXT NOT NULL,
 enabled INTEGER NOT NULL DEFAULT 1,
 created_at TEXT NOT NULL,
 last_used_at TEXT NOT NULL DEFAULT ''
)`)
	return err
}

func normalizeAgentKeyInput(name string, scopes []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || name == "" || utf8.RuneCountInString(name) > agentKeyMaxNameRunes || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", nil, errors.New("name must contain 1–100 characters without control characters")
	}
	if len(scopes) > len(agentKeyScopeOrder) {
		return "", nil, errors.New("too many scopes")
	}
	selected := map[string]bool{"ops:read": true}
	for _, scope := range scopes {
		known := false
		for _, allowed := range agentKeyScopeOrder {
			if scope == allowed {
				known = true
				break
			}
		}
		if !known {
			return "", nil, errors.New("unknown agent scope")
		}
		selected[scope] = true
	}
	normalized := make([]string, 0, len(selected))
	for _, scope := range agentKeyScopeOrder {
		if selected[scope] {
			normalized = append(normalized, scope)
		}
	}
	return name, normalized, nil
}

func agentKeyDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

const agentKeyMetadataColumns = `id,name,prefix,scopes,enabled,created_at,last_used_at`

type agentKeyScanner interface {
	Scan(...any) error
}

func scanAgentKey(row agentKeyScanner) (AgentManagementKey, error) {
	var key AgentManagementKey
	var scopes string
	if err := row.Scan(&key.ID, &key.Name, &key.Prefix, &scopes, &key.Enabled, &key.CreatedAt, &key.LastUsedAt); err != nil {
		return key, err
	}
	if err := json.Unmarshal([]byte(scopes), &key.Scopes); err != nil {
		return AgentManagementKey{}, err
	}
	// Fail closed if persisted scope data is invalid or lacks the mandatory scope.
	if _, _, err := normalizeAgentKeyInput(key.Name, key.Scopes); err != nil || !key.HasScope("ops:read") {
		return AgentManagementKey{}, errors.New("invalid stored agent key metadata")
	}
	return key, nil
}

func dbCreateAgentKey(name string, scopes []string) (AgentManagementKey, string, error) {
	var key AgentManagementKey
	name, scopes, err := normalizeAgentKeyInput(name, scopes)
	if err != nil {
		return key, "", err
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return key, "", err
	}
	token := agentKeyTokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
	encodedScopes, err := json.Marshal(scopes)
	if err != nil {
		return key, "", err
	}
	key = AgentManagementKey{Name: name, Prefix: token[:13], Scopes: scopes, Enabled: true, CreatedAt: nowStr()}
	// A single conditional INSERT makes the capacity check atomic, even across
	// concurrent requests. Deleted keys free capacity; disabled keys do not.
	result, err := db.Exec(`INSERT INTO agent_management_keys(name,token_hash,prefix,scopes,enabled,created_at)
SELECT ?,?,?,?,1,? WHERE (SELECT count(*) FROM agent_management_keys) < ?`,
		key.Name, agentKeyDigest(token), key.Prefix, string(encodedScopes), key.CreatedAt, agentKeyMaxCount)
	if err != nil {
		return AgentManagementKey{}, "", err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return AgentManagementKey{}, "", err
	}
	if count == 0 {
		return AgentManagementKey{}, "", errAgentKeyLimit
	}
	key.ID, err = result.LastInsertId()
	if err != nil {
		return AgentManagementKey{}, "", err
	}
	return key, token, nil
}

func agentKeySensitiveResponse(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
}

func agentKeyError(c *gin.Context, status int, code, message string) {
	agentKeySensitiveResponse(c)
	if status == http.StatusUnauthorized {
		c.Header("WWW-Authenticate", `Bearer realm="agent"`)
	}
	c.AbortWithStatusJSON(status, gin.H{"error": message, "code": code})
}

func decodeAgentKeyBody(c *gin.Context, target any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, agentKeyMaxBodyBytes)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		agentKeyError(c, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		agentKeyError(c, http.StatusBadRequest, "invalid_request", "request body must contain one JSON object")
		return false
	}
	return true
}

func agentKeyPathID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		agentKeyError(c, http.StatusBadRequest, "invalid_request", "invalid agent key ID")
		return 0, false
	}
	return id, true
}

// registerAgentKeyAdminRoutes must be called with the existing adminAuth group.
// No agent credential is accepted by that group or by these CRUD handlers.
func registerAgentKeyAdminRoutes(auth *gin.RouterGroup) {
	keys := auth.Group("/agent-keys", func(c *gin.Context) { agentKeySensitiveResponse(c) })
	keys.GET("", func(c *gin.Context) {
		rows, err := db.Query(`SELECT ` + agentKeyMetadataColumns + ` FROM agent_management_keys ORDER BY id DESC LIMIT 100`)
		if err != nil {
			agentKeyError(c, 500, "internal_error", "unable to list agent keys")
			return
		}
		defer rows.Close()
		items := make([]AgentManagementKey, 0)
		for rows.Next() {
			key, err := scanAgentKey(rows)
			if err != nil {
				agentKeyError(c, 500, "internal_error", "unable to list agent keys")
				return
			}
			items = append(items, key)
		}
		if err := rows.Err(); err != nil {
			agentKeyError(c, 500, "internal_error", "unable to list agent keys")
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	})
	keys.POST("", func(c *gin.Context) {
		var req struct {
			Name   string   `json:"name"`
			Scopes []string `json:"scopes"`
		}
		if !decodeAgentKeyBody(c, &req) {
			return
		}
		name, scopes, err := normalizeAgentKeyInput(req.Name, req.Scopes)
		if err != nil {
			agentKeyError(c, 400, "invalid_request", err.Error())
			return
		}
		key, token, err := dbCreateAgentKey(name, scopes)
		if errors.Is(err, errAgentKeyLimit) {
			agentKeyError(c, http.StatusConflict, "agent_key_limit", "at most 100 agent keys may exist; delete an unused key first")
			return
		}
		if err != nil {
			agentKeyError(c, 500, "internal_error", "unable to create agent key")
			return
		}
		c.JSON(http.StatusCreated, gin.H{"key": key, "token": token})
	})
	keys.PATCH("/:id", func(c *gin.Context) {
		id, ok := agentKeyPathID(c)
		if !ok {
			return
		}
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if !decodeAgentKeyBody(c, &req) {
			return
		}
		if req.Enabled == nil {
			agentKeyError(c, 400, "invalid_request", "enabled must be a boolean")
			return
		}
		// RETURNING reads back the same row that was changed, without a race
		// against a concurrent DELETE or PATCH.
		key, err := scanAgentKey(db.QueryRow(`UPDATE agent_management_keys SET enabled=? WHERE id=? RETURNING `+agentKeyMetadataColumns, *req.Enabled, id))
		if errors.Is(err, sql.ErrNoRows) {
			agentKeyError(c, 404, "agent_key_not_found", "agent key not found")
			return
		}
		if err != nil {
			agentKeyError(c, 500, "internal_error", "unable to update agent key")
			return
		}
		c.JSON(http.StatusOK, key)
	})
	keys.DELETE("/:id", func(c *gin.Context) {
		id, ok := agentKeyPathID(c)
		if !ok {
			return
		}
		result, err := db.Exec(`DELETE FROM agent_management_keys WHERE id=?`, id)
		if err != nil {
			agentKeyError(c, 500, "internal_error", "unable to delete agent key")
			return
		}
		count, err := result.RowsAffected()
		if err != nil {
			agentKeyError(c, 500, "internal_error", "unable to delete agent key")
			return
		}
		if count == 0 {
			agentKeyError(c, 404, "agent_key_not_found", "agent key not found")
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

// Both authenticated traffic and invalid credential attempts are bounded. The
// registry stores only IPs and digests, never bearer tokens, and cannot grow
// without limit under rotating-IP/token attacks. State is process-local.
type agentKeyRateEntry struct {
	limiter  *rate.Limiter
	lastUsed time.Time
	active   int
}

type agentKeyRateRegistry struct {
	sync.Mutex
	global *rate.Limiter
	items  map[string]*agentKeyRateEntry
}

var agentKeyRates = newAgentKeyRateRegistry()

func newAgentKeyRateRegistry() *agentKeyRateRegistry {
	return &agentKeyRateRegistry{global: rate.NewLimiter(200, 200), items: make(map[string]*agentKeyRateEntry)}
}

func (registry *agentKeyRateRegistry) allow(name string, perSecond rate.Limit, burst int, concurrent bool) (func(), bool) {
	registry.Lock()
	defer registry.Unlock()
	now := time.Now()
	entry := registry.items[name]
	if entry == nil {
		if len(registry.items) >= 4096 {
			for key, candidate := range registry.items {
				if candidate.active == 0 && now.Sub(candidate.lastUsed) > 5*time.Minute {
					delete(registry.items, key)
				}
			}
			if len(registry.items) >= 4096 {
				return nil, false
			}
		}
		entry = &agentKeyRateEntry{limiter: rate.NewLimiter(perSecond, burst)}
		registry.items[name] = entry
	}
	entry.lastUsed = now
	if (concurrent && entry.active >= 4) || !entry.limiter.AllowN(now, 1) {
		return nil, false
	}
	if !concurrent {
		return nil, true
	}
	entry.active++
	return func() {
		registry.Lock()
		entry.active--
		registry.Unlock()
	}, true
}

func agentKeyRateError(c *gin.Context) {
	c.Header("Retry-After", "1")
	agentKeyError(c, http.StatusTooManyRequests, "agent_rate_limited", "agent request rate limit exceeded")
}

// agentKeyAuth accepts only a dedicated Bearer credential, never cookies,
// sessions, query parameters, x-api-key, or ordinary inference API keys.
func agentKeyAuth(requiredScope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		agentKeySensitiveResponse(c)
		registry := agentKeyRates
		if !registry.global.Allow() {
			agentKeyRateError(c)
			return
		}
		if _, ok := registry.allow("ip:"+c.ClientIP(), 10, 40, false); !ok {
			agentKeyRateError(c)
			return
		}
		headers := c.Request.Header.Values("Authorization")
		if len(headers) != 1 || !strings.HasPrefix(headers[0], "Bearer ") {
			agentKeyError(c, 401, "invalid_agent_key", "a valid agent Bearer key is required")
			return
		}
		token := strings.TrimPrefix(headers[0], "Bearer ")
		if len(token) != agentKeyTokenLength || !strings.HasPrefix(token, agentKeyTokenPrefix) {
			agentKeyError(c, 401, "invalid_agent_key", "invalid or disabled agent key")
			return
		}
		if decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, agentKeyTokenPrefix)); err != nil || len(decoded) != 32 {
			agentKeyError(c, 401, "invalid_agent_key", "invalid or disabled agent key")
			return
		}
		digest := agentKeyDigest(token)
		// Do not cache authentication: disable/delete take effect on the very
		// next request. UPDATE also records successful use atomically.
		key, err := scanAgentKey(db.QueryRow(`UPDATE agent_management_keys SET last_used_at=? WHERE token_hash=? AND enabled=1 RETURNING `+agentKeyMetadataColumns, nowStr(), digest))
		if err != nil {
			agentKeyError(c, 401, "invalid_agent_key", "invalid or disabled agent key")
			return
		}
		release, ok := registry.allow("key:"+digest, 5, 20, true)
		if !ok {
			agentKeyRateError(c)
			return
		}
		defer release()
		c.Set("agentKey", key)
		if requiredScope != "" && !key.HasScope(requiredScope) {
			agentKeyError(c, 403, "insufficient_agent_scope", "agent key lacks required scope: "+requiredScope)
			return
		}
		c.Next()
	}
}

func agentRequireScope(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		value, exists := c.Get("agentKey")
		key, ok := value.(AgentManagementKey)
		if !exists || !ok || !key.Enabled {
			agentKeyError(c, 401, "invalid_agent_key", "a valid agent Bearer key is required")
			return
		}
		if !key.HasScope(scope) {
			agentKeyError(c, 403, "insufficient_agent_scope", "agent key lacks required scope: "+scope)
			return
		}
		c.Next()
	}
}
