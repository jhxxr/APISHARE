package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	agentMCPPreparationTTL           = 5 * time.Minute
	agentMCPReplayTTL                = 24 * time.Hour
	agentMCPPreparationCapacity      = 2048
	agentMCPActorPreparationCapacity = 64
)

type agentMCPPreparation struct {
	ActorID     int64
	ActorDigest string
	Action      string
	Params      map[string]any
	ParamsHash  string
	ConfigHash  string
	Expires     time.Time
	RetainUntil time.Time
	Key         string
	State       string // prepared -> running -> done. No transition ever permits rerun.
	Result      agentMCPResult
	AdminPlan   *agentMCPAdminPlan // nil for legacy operational preparations
}
type agentMCPPreparationStore struct {
	sync.Mutex
	entries map[string]*agentMCPPreparation
	// An actor cannot reuse an execution key for a different preparation/action.
	keys map[string]string
}

var agentMCPPreparations = agentMCPPreparationStore{entries: map[string]*agentMCPPreparation{}, keys: map[string]string{}}

// Lazy cleanup is bounded by a fixed capacity. Running records are never
// evicted, even after retention, because eviction must not allow duplicate work.
func (s *agentMCPPreparationStore) cleanup(now time.Time) {
	for id, p := range s.entries {
		expired := p.State == "prepared" && !now.Before(p.Expires)
		finished := p.State == "done" && !now.Before(p.RetainUntil)
		if expired || finished {
			delete(s.entries, id)
			if p.Key != "" {
				delete(s.keys, p.ActorDigest+":"+p.Key)
			}
		}
	}
}
func agentMCPHash(value any) string {
	b, _ := json.Marshal(value)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Hash all persisted upstream fields including credential/header/model changes.
// Proxy credentials are included explicitly because Password has json:"-".
// Hashes involving secrets remain internal; only the parameter hash is exposed.
func agentMCPConfig(up *Upstream) (string, error) {
	state := map[string]any{"upstream": up}
	for _, id := range []int64{up.ProxyID, up.PoolProxyID} {
		if id == 0 {
			continue
		}
		proxy, err := dbGetOutboundProxy(id)
		if err != nil {
			return "", err
		}
		state["proxy_"+stringID(id)] = map[string]any{"metadata": proxy, "password": proxy.Password}
	}
	return agentMCPHash(state), nil
}
func stringID(id int64) string { return agentMCPArgID(map[string]any{"upstream_id": id}) }
func agentMCPActor(c *gin.Context) (int64, string) {
	id, _ := agentOpsIdentity(c)
	return id, agentKeyDigest(strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "))
}
func agentMCPCheckUpstream(up *Upstream, action string, params map[string]any) string {
	if action == "ops_cooldown_reset" {
		return ""
	}
	model, _ := params["model"].(string)
	if !up.Enabled || !validUpstreamType(up.Type) || !up.servesModel(model) {
		return "upstream_model_not_available"
	}
	return ""
}
func agentMCPLoad(id int64) (*Upstream, string) {
	up, err := dbGetUpstream(id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "upstream_not_found"
	}
	if err != nil {
		return nil, "upstream_unavailable"
	}
	return up, ""
}

func agentMCPPrepare(c *gin.Context, tool agentMCPTool, params map[string]any) agentMCPResult {
	actor, digest := agentMCPActor(c)
	action := strings.TrimSuffix(tool.Name, "_prepare")
	up, code := agentMCPLoad(agentMCPNumber(params, "upstream_id"))
	if code != "" {
		return agentMCPFailure(code)
	}
	if code = agentMCPCheckUpstream(up, action, params); code != "" {
		return agentMCPFailure(code)
	}
	hash, err := agentMCPConfig(up)
	if err != nil {
		return agentMCPFailure("upstream_unavailable")
	}
	// Freeze a normalized copy; caller-owned maps must never mutate a claim.
	normalized := map[string]any{}
	for k, v := range params {
		normalized[k] = v
	}
	if action == "ops_probe" {
		normalized["message"] = "Reply with OK."
	}
	entropy := make([]byte, 32)
	if _, err := rand.Read(entropy); err != nil {
		return agentMCPFailure("preparation_unavailable")
	}
	id := base64.RawURLEncoding.EncodeToString(entropy)
	now := time.Now()
	p := &agentMCPPreparation{ActorID: actor, ActorDigest: digest, Action: action, Params: normalized, ParamsHash: agentMCPHash(normalized), ConfigHash: hash, Expires: now.Add(agentMCPPreparationTTL), State: "prepared"}
	s := &agentMCPPreparations
	s.Lock()
	s.cleanup(now)
	count := 0
	for _, entry := range s.entries {
		if entry.ActorDigest == digest {
			count++
		}
	}
	if len(s.entries) >= agentMCPPreparationCapacity || count >= agentMCPActorPreparationCapacity {
		s.Unlock()
		return agentMCPFailure("preparation_capacity")
	}
	s.entries[id] = p
	s.Unlock()
	summary := map[string]any{"action": action, "upstream_id": up.ID, "side_effect": "clear_cooldown", "human_approval": false}
	if action != "ops_cooldown_reset" {
		summary["side_effect"] = "provider_request_may_incur_charges"
		summary["model"] = normalized["model"]
		summary["max_tokens"] = normalized["max_tokens"]
		// No custom prompt echo, provider reply, labels, URLs or credentials.
		summary["message_bytes"] = len(normalized["message"].(string))
	}
	return agentMCPResultData(map[string]any{"ok": true, "preparation_id": id, "parameters_hash": p.ParamsHash, "expires_at": p.Expires.UTC().Format(time.RFC3339), "summary": summary, "execution_tool": action + "_execute", "notice": "Preparation does not execute the action and is NOT human approval. State is process-local and lost on restart; use the same preparation_id and idempotency_key for retries."}, false)
}

func agentMCPExecute(c *gin.Context, tool agentMCPTool, args map[string]any) (result agentMCPResult) {
	actor, digest := agentMCPActor(c)
	id := args["preparation_id"].(string)
	key := args["idempotency_key"].(string)
	now := time.Now()
	s := &agentMCPPreparations
	s.Lock()
	p, ok := s.entries[id]
	if !ok || p.ActorID != actor || p.ActorDigest != digest || p.Action != strings.TrimSuffix(tool.Name, "_execute") {
		s.Unlock()
		return agentMCPFailure("preparation_invalid")
	}
	if p.State == "prepared" && !now.Before(p.Expires) {
		s.Unlock()
		return agentMCPFailure("preparation_expired")
	}
	if p.State == "done" && !now.Before(p.RetainUntil) {
		s.Unlock()
		return agentMCPFailure("preparation_expired")
	}
	if p.Key != "" {
		if p.Key != key {
			s.Unlock()
			return agentMCPFailure("idempotency_conflict")
		}
		if p.State == "running" {
			s.Unlock()
			return agentMCPFailure("execution_in_progress")
		}
		cached := p.Result
		s.Unlock()
		return cached
	}
	if other, exists := s.keys[digest+":"+key]; exists && other != id {
		s.Unlock()
		return agentMCPFailure("idempotency_conflict")
	}
	p.Key = key
	p.State = "running"
	p.RetainUntil = now.Add(agentMCPReplayTTL)
	s.keys[digest+":"+key] = id
	s.Unlock()
	// Claim before all business checks: every terminal outcome is consumed and
	// replayed. No ambiguous provider error or cancellation can trigger rerun.
	result = agentMCPFailure("execution_outcome_unknown")
	defer func() {
		s.Lock()
		p.Result = result
		p.State = "done"
		p.RetainUntil = time.Now().Add(agentMCPReplayTTL)
		s.Unlock()
	}()
	// Recheck credentials/scopes immediately before work, not cached preparation
	// scopes. Revocation affects replay as well through the outer authentication.
	current, err := scanAgentKey(db.QueryRow(`SELECT `+agentKeyMetadataColumns+` FROM agent_management_keys WHERE id=? AND token_hash=? AND enabled=1`, actor, digest))
	if err != nil || !current.HasScope(tool.Scope) {
		return agentMCPFailure("insufficient_scope")
	}
	up, code := agentMCPLoad(agentMCPNumber(p.Params, "upstream_id"))
	if code != "" {
		return agentMCPFailure(code)
	}
	if code = agentMCPCheckUpstream(up, p.Action, p.Params); code != "" {
		return agentMCPFailure(code)
	}
	hash, err := agentMCPConfig(up)
	if err != nil {
		return agentMCPFailure("upstream_unavailable")
	}
	if hash != p.ConfigHash || agentMCPHash(p.Params) != p.ParamsHash {
		return agentMCPFailure("configuration_changed")
	}
	if p.Action == "ops_cooldown_reset" {
		if !agentOpsResetQuota.allow(actor, time.Now(), 10, 3) {
			agentOpsAuditReset(actor, up.ID, "rate_limited")
			return agentMCPFailure("recovery_rate_limited")
		}
		up.clearCooldowns()
		agentOpsAuditReset(actor, up.ID, "success")
		return agentMCPResultData(map[string]any{"ok": true, "upstream_id": up.ID, "action": "cooldown_reset", "health": "not_probed"}, false)
	}
	select {
	case agentOpsProbeSlots <- struct{}{}:
		defer func() { <-agentOpsProbeSlots }()
	default:
		return agentMCPFailure("probe_busy")
	}
	if !agentOpsProbeQuota.allow(actor, time.Now(), 12, 6) {
		return agentMCPFailure("probe_rate_limited")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	model := p.Params["model"].(string)
	message := p.Params["message"].(string)
	max := int(agentMCPNumber(p.Params, "max_tokens"))
	response, status, err := testUpstreamModel(ctx, up, model, message, max, false)
	if err != nil || response == nil || status < 200 || status >= 300 {
		code := "probe_failed"
		if ctx.Err() != nil {
			code = "probe_timeout_or_cancelled"
		}
		failure := agentMCPFailure(code)
		failure.StructuredContent["upstream_id"] = up.ID
		failure.StructuredContent["status"] = status
		return agentMCPResultData(failure.StructuredContent, true)
	}
	data := map[string]any{"ok": true, "upstream_id": up.ID, "model": model, "status": status, "latency_ms": time.Since(start).Milliseconds(), "stream": false, "max_tokens": max, "input_tokens": nil, "output_tokens": nil}
	if response.Usage.InKnown {
		data["input_tokens"] = response.Usage.Prompt
	}
	if response.Usage.OutKnown {
		data["output_tokens"] = response.Usage.Completion
	}
	return agentMCPResultData(data, false)
}
