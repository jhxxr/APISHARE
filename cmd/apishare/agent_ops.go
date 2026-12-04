package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const agentOpsBasePath = "/api/agent/v1"

// These endpoints intentionally do not reuse administrator handlers or serialize
// Upstream/CallLog: those contain credentials, raw errors and client identities.
func registerAgentOpsRoutes(r *gin.Engine) {
	api := r.Group(agentOpsBasePath, agentKeyAuth(""))
	api.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
	})
	api.GET("/prompt", agentRequireScope("ops:read"), serveAgentOpsPrompt)
	api.GET("/health", agentRequireScope("ops:read"), serveAgentOpsHealth)
	api.GET("/overview", agentRequireScope("ops:read"), serveAgentOpsOverview)
	api.GET("/upstreams", agentRequireScope("ops:read"), serveAgentOpsUpstreams)
	api.GET("/logs", agentRequireScope("logs:read"), serveAgentOpsLogs)
	api.GET("/traces/:trace_id", agentRequireScope("logs:read"), serveAgentOpsLogs)
	api.POST("/upstreams/:id/probe", agentRequireScope("probe:run"), serveAgentOpsProbe)
	api.POST("/upstreams/:id/model-test", agentRequireScope("probe:run"), serveAgentOpsProbe)
	// Gin interprets the colon in this suffix as a parameter. The handler
	// validates its exact value before doing anything, to keep the API literal.
	api.POST("/upstreams/:id/cooldown:reset", agentRequireScope("upstream:recover"), serveAgentOpsReset)
}

func agentOpsError(c *gin.Context, status int, code string) {
	// Controlled codes only; never return SQL, upstream errors or request data.
	c.AbortWithStatusJSON(status, gin.H{"error": code})
}

func agentOpsQuery(c *gin.Context, allowed ...string) bool {
	set := make(map[string]bool, len(allowed))
	for _, field := range allowed {
		set[field] = true
	}
	values, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil || len(c.Request.URL.RawQuery) > 4096 {
		agentOpsError(c, 400, "invalid_query")
		return false
	}
	for key, values := range values {
		if !set[key] || len(values) != 1 || values[0] == "" {
			agentOpsError(c, 400, "invalid_query")
			return false
		}
	}
	return true
}

func agentOpsPositiveID(value string) (int64, bool) {
	if value == "" || len(value) > 19 || strings.Trim(value, "0123456789") != "" {
		return 0, false
	}
	id, err := strconv.ParseInt(value, 10, 64)
	return id, err == nil && id > 0
}

func agentOpsPage(c *gin.Context) (page, size int, ok bool) {
	page, size = 1, 50
	for _, field := range []string{"page", "size"} {
		if value := c.Query(field); value != "" {
			n, valid := agentOpsPositiveID(value)
			limit := int64(1000)
			if field == "size" {
				limit = 100
			}
			if !valid || n > limit {
				agentOpsError(c, 400, "invalid_pagination")
				return 0, 0, false
			}
			if field == "page" {
				page = int(n)
			} else {
				size = int(n)
			}
		}
	}
	return page, size, true
}

func agentOpsContext(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), 5*time.Second)
}

func serveAgentOpsHealth(c *gin.Context) {
	if !agentOpsQuery(c) {
		return
	}
	ctx, cancel := agentOpsContext(c)
	defer cancel()
	if db == nil || db.PingContext(ctx) != nil {
		c.JSON(503, gin.H{"status": "degraded", "process": "responding", "database": "unavailable", "upstreams": "not_checked", "checked_at": time.Now().UTC().Format(time.RFC3339)})
		return
	}
	c.JSON(200, gin.H{"status": "ok", "process": "responding", "database": "reachable", "upstreams": "not_checked", "checked_at": time.Now().UTC().Format(time.RFC3339)})
}

func serveAgentOpsOverview(c *gin.Context) {
	if !agentOpsQuery(c) {
		return
	}
	ctx, cancel := agentOpsContext(c)
	defer cancel()
	data, err := buildDashboard(ctx, beijingNow())
	if err != nil {
		agentOpsError(c, 500, "overview_unavailable")
		return
	}
	// Rankings are deliberately omitted: key names and historic free-form
	// model/upstream labels need not be exposed to an operations reader.
	c.JSON(200, gin.H{"generated_at": data.GeneratedAt, "kpi": data.KPI, "trend": data.Trend, "cache": data.Cache})
}

type agentOpsUpstream struct {
	ID               int64    `json:"id"`
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Enabled          bool     `json:"enabled"`
	Models           []string `json:"models"`
	Priority         int      `json:"priority"`
	Weight           int      `json:"weight"`
	CooldownDisabled bool     `json:"cooldown_disabled"`
	CooldownUntil    *string  `json:"cooldown_until"`
	CoolingDown      bool     `json:"cooling_down"`
	Health           string   `json:"health"`
}

func agentOpsSafeUpstream(up *Upstream) agentOpsUpstream {
	models := []string{}
	for _, model := range strings.Split(up.Models, ",") {
		if model = strings.TrimSpace(model); model != "" {
			models = append(models, model)
		}
	}
	item := agentOpsUpstream{ID: up.ID, Name: up.Name, Type: up.Type, Enabled: up.Enabled, Models: models, Priority: up.Priority, Weight: up.Weight, CooldownDisabled: up.CooldownDisabled, Health: "not_probed"}
	if until := up.cooldownUntil(); !until.IsZero() {
		value := until.UTC().Format(time.RFC3339)
		item.CooldownUntil, item.CoolingDown = &value, true
	}
	return item
}

func serveAgentOpsUpstreams(c *gin.Context) {
	if !agentOpsQuery(c, "page", "size") {
		return
	}
	page, size, ok := agentOpsPage(c)
	if !ok {
		return
	}
	upstreams, err := dbListUpstreams()
	if err != nil {
		agentOpsError(c, 500, "upstreams_unavailable")
		return
	}
	items := []agentOpsUpstream{}
	start := (page - 1) * size
	for i := start; i < len(upstreams) && i < start+size; i++ {
		items = append(items, agentOpsSafeUpstream(&upstreams[i]))
	}
	c.JSON(200, gin.H{"items": items, "page": page, "size": size, "total": len(upstreams)})
}

var agentOpsIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\-]{0,127}$`)
var agentOpsTraceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_\-]{0,127}$`)

type agentOpsLog struct {
	ID               int64   `json:"id"`
	UpstreamID       int64   `json:"upstream_id"`
	Model            string  `json:"model"`
	Endpoint         string  `json:"endpoint"`
	Status           int     `json:"status"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	LatencyMS        int64   `json:"latency_ms"`
	FirstTokenMS     int64   `json:"first_token_ms"`
	DurationMS       int64   `json:"duration_ms"`
	TraceID          string  `json:"trace_id"`
	CreatedAt        string  `json:"created_at"`
	ErrorSummary     string  `json:"error_summary"`
}

func agentOpsSafeLog(item *agentOpsLog) {
	if !agentOpsIdentifier.MatchString(item.Model) {
		item.Model = "[omitted]"
	}
	if item.TraceID != "" && !agentOpsTraceID.MatchString(item.TraceID) {
		item.TraceID = "[omitted]"
	}
	switch item.Endpoint {
	case "/v1/chat/completions", "/v1/responses", "/v1/responses/compact", "/v1/messages", "/v1/embeddings", "/v1/audio/speech", "/v1/audio/transcriptions", "/v1/audio/translations", "/v1/realtime", "/v1/realtime/calls", "/v1/models":
	default:
		item.Endpoint = "other"
	}
	item.ErrorSummary = ""
	if item.Status < 200 || item.Status >= 300 {
		item.ErrorSummary = "request_failed"
	}
	// Stored timestamps are server-generated; don't echo malformed imported data.
	if _, err := time.Parse(time.RFC3339, item.CreatedAt); err != nil {
		item.CreatedAt = ""
	}
}

func agentOpsLogWindow(c *gin.Context) (time.Time, time.Time, bool) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now
	if value := c.Query("end"); value != "" {
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil || parsed.After(now) {
			agentOpsError(c, 400, "invalid_time_window")
			return time.Time{}, time.Time{}, false
		}
		end = parsed
	}
	start := end.Add(-24 * time.Hour)
	if value := c.Query("start"); value != "" {
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			agentOpsError(c, 400, "invalid_time_window")
			return time.Time{}, time.Time{}, false
		}
		start = parsed
	}
	if !start.Before(end) || end.Sub(start) > 7*24*time.Hour || start.Before(now.Add(-30*24*time.Hour)) {
		agentOpsError(c, 400, "invalid_time_window")
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

func serveAgentOpsLogs(c *gin.Context) {
	if !agentOpsQuery(c, "page", "size", "start", "end", "upstream_id", "model", "status") {
		return
	}
	page, size, ok := agentOpsPage(c)
	if !ok {
		return
	}
	start, end, ok := agentOpsLogWindow(c)
	if !ok {
		return
	}
	conditions := []string{"unixepoch(created_at)>=?", "unixepoch(created_at)<=?"}
	args := []any{start.Unix(), end.Unix()}
	if id := c.Param("trace_id"); id != "" {
		if !agentOpsTraceID.MatchString(id) {
			agentOpsError(c, 400, "invalid_trace_id")
			return
		}
		conditions, args = append(conditions, "trace_id=?"), append(args, id)
	}
	if value := c.Query("upstream_id"); value != "" {
		id, valid := agentOpsPositiveID(value)
		if !valid {
			agentOpsError(c, 400, "invalid_upstream_id")
			return
		}
		conditions, args = append(conditions, "upstream_id=?"), append(args, id)
	}
	if value := c.Query("model"); value != "" {
		if !agentOpsIdentifier.MatchString(value) {
			agentOpsError(c, 400, "invalid_model")
			return
		}
		conditions, args = append(conditions, "model=?"), append(args, value)
	}
	switch c.Query("status") {
	case "":
	case "success":
		conditions = append(conditions, "status BETWEEN 200 AND 299")
	case "failed":
		conditions = append(conditions, "status NOT BETWEEN 200 AND 299")
	default:
		agentOpsError(c, 400, "invalid_status")
		return
	}
	where := strings.Join(conditions, " AND ")
	ctx, cancel := agentOpsContext(c)
	defer cancel()
	// Select only the independent DTO columns; raw errors, JSON payloads,
	// IPs, client identity and API key metadata never leave the database here.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		agentOpsError(c, 500, "logs_unavailable")
		return
	}
	defer tx.Rollback()
	var total int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM call_logs WHERE "+where, args...).Scan(&total); err != nil {
		agentOpsError(c, 500, "logs_unavailable")
		return
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,upstream_id,model,endpoint,status,prompt_tokens,completion_tokens,cost_usd,latency_ms,first_token_ms,duration_ms,trace_id,created_at FROM call_logs WHERE `+where+` ORDER BY unixepoch(created_at) DESC,id DESC LIMIT ? OFFSET ?`, append(args, size, (page-1)*size)...)
	if err != nil {
		agentOpsError(c, 500, "logs_unavailable")
		return
	}
	items := []agentOpsLog{}
	for rows.Next() {
		var item agentOpsLog
		if err = rows.Scan(&item.ID, &item.UpstreamID, &item.Model, &item.Endpoint, &item.Status, &item.PromptTokens, &item.CompletionTokens, &item.CostUSD, &item.LatencyMS, &item.FirstTokenMS, &item.DurationMS, &item.TraceID, &item.CreatedAt); err != nil {
			break
		}
		agentOpsSafeLog(&item)
		items = append(items, item)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil || tx.Commit() != nil {
		agentOpsError(c, 500, "logs_unavailable")
		return
	}
	c.JSON(200, gin.H{"items": items, "total": total, "page": page, "size": size, "start": start.Format(time.RFC3339), "end": end.Format(time.RFC3339)})
}

func agentOpsIdentity(c *gin.Context) (int64, []string) {
	key, _ := c.Get("agentKey")
	switch key := key.(type) {
	case AgentManagementKey:
		return key.ID, key.Scopes
	case *AgentManagementKey:
		if key != nil {
			return key.ID, key.Scopes
		}
	}
	return 0, nil
}

// Fixed-window quotas are process local, shared across all agent tokens. The
// global quota prevents token rotation bypass; idle key entries are discarded.
// Administrator test endpoints are intentionally outside these agent quotas.
type agentOpsQuota struct {
	sync.Mutex
	start time.Time
	count int
	keys  map[int64]int
}

func (q *agentOpsQuota) allow(id int64, now time.Time, globalLimit, keyLimit int) bool {
	q.Lock()
	defer q.Unlock()
	if q.start.IsZero() || now.Sub(q.start) >= time.Minute {
		q.start, q.count, q.keys = now, 0, map[int64]int{}
	}
	if id <= 0 || q.count >= globalLimit || q.keys[id] >= keyLimit {
		return false
	}
	q.count++
	q.keys[id]++
	return true
}

var agentOpsProbeQuota agentOpsQuota
var agentOpsResetQuota agentOpsQuota
var agentOpsProbeSlots = make(chan struct{}, 2)

func agentOpsDecode(c *gin.Context, target any, optional bool) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	var raw json.RawMessage
	err := decoder.Decode(&raw)
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	if err != nil || len(raw) == 0 || raw[0] != '{' {
		agentOpsError(c, 400, "invalid_body")
		return false
	}
	fields := json.NewDecoder(strings.NewReader(string(raw)))
	fields.DisallowUnknownFields()
	if fields.Decode(target) != nil {
		agentOpsError(c, 400, "invalid_body")
		return false
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		agentOpsError(c, 400, "invalid_body")
		return false
	}
	return true
}

func agentOpsLoadUpstream(c *gin.Context, id int64) *Upstream {
	up, err := dbGetUpstream(id)
	if errors.Is(err, sql.ErrNoRows) {
		agentOpsError(c, 404, "upstream_not_found")
		return nil
	}
	if err != nil {
		agentOpsError(c, 500, "upstream_unavailable")
		return nil
	}
	return up
}

func serveAgentOpsProbe(c *gin.Context) {
	if !agentOpsQuery(c) {
		return
	}
	var input struct {
		Model     string `json:"model"`
		Message   string `json:"message"`
		MaxTokens int    `json:"max_tokens"`
	}
	if !agentOpsDecode(c, &input, false) {
		return
	}
	probe := strings.HasSuffix(c.FullPath(), "/probe")
	upstreamID, valid := agentOpsPositiveID(c.Param("id"))
	if probe && input.Message != "" {
		agentOpsError(c, 400, "invalid_probe")
		return
	}
	if !valid {
		agentOpsError(c, 400, "invalid_upstream_id")
		return
	}
	if !agentOpsIdentifier.MatchString(input.Model) {
		agentOpsError(c, 400, "invalid_model")
		return
	}
	if input.MaxTokens < 0 || input.MaxTokens > 1024 || len(input.Message) > 2048 {
		agentOpsError(c, 400, "invalid_probe_limits")
		return
	}
	if input.MaxTokens == 0 {
		input.MaxTokens = 64
	}
	if strings.TrimSpace(input.Message) == "" {
		input.Message = "Reply with OK."
	}
	up := agentOpsLoadUpstream(c, upstreamID)
	if up == nil {
		return
	}
	if !up.Enabled || !validUpstreamType(up.Type) || !up.servesModel(input.Model) {
		agentOpsError(c, 400, "upstream_model_not_available")
		return
	}
	id, _ := agentOpsIdentity(c)
	select {
	case agentOpsProbeSlots <- struct{}{}:
		defer func() { <-agentOpsProbeSlots }()
	default:
		c.Header("Retry-After", "60")
		agentOpsError(c, 429, "probe_busy")
		return
	}
	if !agentOpsProbeQuota.allow(id, time.Now(), 12, 6) {
		c.Header("Retry-After", "60")
		agentOpsError(c, 429, "probe_rate_limited")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	result, status, err := testUpstreamModel(ctx, up, input.Model, input.Message, input.MaxTokens, false)
	// Discard reply/thinking/finish/error text completely. A provider can echo
	// credentials or arbitrary headers even on a successful response.
	response := gin.H{"ok": err == nil && result != nil, "upstream_id": up.ID, "model": input.Model, "status": status, "latency_ms": time.Since(start).Milliseconds(), "stream": false, "max_tokens": input.MaxTokens, "input_tokens": nil, "output_tokens": nil, "error_summary": ""}
	if err != nil || result == nil {
		response["error_summary"] = "probe_failed"
		if ctx.Err() != nil {
			response["error_summary"] = "probe_timeout_or_cancelled"
		}
	} else {
		if result.Usage.InKnown {
			response["input_tokens"] = result.Usage.Prompt
		}
		if result.Usage.OutKnown {
			response["output_tokens"] = result.Usage.Completion
		}
	}
	c.JSON(200, response)
}

// Application-log audit only: retention/durability belongs to the deployment's
// log collector, not a dedicated database audit ledger. Never log credentials,
// untrusted labels, request bodies, network addresses or provider errors.
func agentOpsAuditReset(actorID, upstreamID int64, result string) {
	log.Printf("agent_ops_audit action=cooldown_reset actor_id=%d upstream_id=%d result=%s", actorID, upstreamID, result)
}

func serveAgentOpsReset(c *gin.Context) {
	actorID, _ := agentOpsIdentity(c)
	id, valid := agentOpsPositiveID(c.Param("id"))
	outcome := "rejected"
	defer func() { agentOpsAuditReset(actorID, id, outcome) }()
	if c.Param("reset") != ":reset" {
		agentOpsError(c, 404, "not_found")
		return
	}
	if !valid {
		agentOpsError(c, 400, "invalid_upstream_id")
		return
	}
	if !agentOpsQuery(c) {
		return
	}
	var input struct{}
	if !agentOpsDecode(c, &input, true) {
		return
	}
	up := agentOpsLoadUpstream(c, id)
	if up == nil {
		return
	}
	if !agentOpsResetQuota.allow(actorID, time.Now(), 10, 3) {
		outcome = "rate_limited"
		c.Header("Retry-After", "60")
		agentOpsError(c, 429, "recovery_rate_limited")
		return
	}
	up.clearCooldowns()
	outcome = "success"
	c.JSON(200, gin.H{"ok": true, "upstream_id": id, "action": "cooldown_reset", "health": "not_probed"})
}
