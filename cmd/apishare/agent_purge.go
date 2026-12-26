package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"apishare/internal/agentpurge"
	"github.com/gin-gonic/gin"
)

const agentPurgePolicySetting = "agent_purge_policy"

var agentPurgeConfigMu sync.Mutex

type agentPurgePair struct {
	Model      string `json:"model"`
	UpstreamID int64  `json:"upstream_id"`
}

type agentPurgePolicy struct {
	Enabled  bool             `json:"enabled"`
	Revision int64            `json:"revision"`
	Pairs    []agentPurgePair `json:"pairs"`
}

type userAgentPurgeConfig struct {
	Enabled   bool             `json:"enabled"`
	Revision  int64            `json:"revision"`
	Mode      string           `json:"mode"`
	PersonaID string           `json:"persona_id"`
	Pairs     []agentPurgePair `json:"pairs,omitempty"`   // Legacy preference; routing is controlled by the administrator.
	Clients   []string         `json:"clients,omitempty"` // Legacy preference; all clients now share the user switch.
}

type agentPurgePairOption struct {
	Model        string `json:"model"`
	UpstreamID   int64  `json:"upstream_id"`
	UpstreamName string `json:"upstream_name"`
	UpstreamType string `json:"upstream_type"`
	Enabled      bool   `json:"enabled,omitempty"`
}

type agentPurgeRequestState struct {
	policy agentPurgePolicy
	user   userAgentPurgeConfig
}

type agentPurgeReceipt struct {
	Persona string `json:"persona"`
	Mode    string `json:"mode"`
	Name    string `json:"name,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

func newAgentPurgeReceipt(id, mode string) *agentPurgeReceipt {
	persona, ok := agentpurge.Lookup(id)
	if !ok {
		return nil
	}
	return &agentPurgeReceipt{Persona: persona.ID, Mode: mode, Name: persona.Name, SHA256: persona.SHA256}
}

type agentPurgeBudgetError struct {
	Model string
	Input int
	Limit int
}

func (e *agentPurgeBudgetError) Error() string {
	return fmt.Sprintf("使用所选提示词后，模型 %s 的输入预估 %d tokens，无法在 %d tokens 窗口内保留输出余量；请缩短上下文或选择较短模板", e.Model, e.Input, e.Limit)
}

// Account for the final template after provider shaping. The original canonical
// request remains untouched for affinity, routing and retries.
func boundAgentPurgeBody(body []byte, format clientFormat, model string, task *relayTask) ([]byte, error) {
	limits := task.contextLimits(model)
	limit := effectiveModelContextLimit(model, limits)
	if limit <= 0 {
		return body, nil
	}
	cr, err := parseClientRequest(format, body, model)
	if err != nil || cr.ConversionError != nil {
		// Opaque native extensions cannot be estimated as a complete transcript.
		return body, nil
	}
	input := estimateRequestContextTokens(cr)
	if input+256 >= limit {
		return nil, &agentPurgeBudgetError{Model: model, Input: input, Limit: limit}
	}
	raw, err := decodeProtocolObject(body)
	if err != nil {
		return body, nil
	}
	if !clampNativeMaxTokensFields(raw, format, model, input, limits) {
		if cr.MaxTokens > 0 && input+cr.MaxTokens+256 > limit {
			return nil, &agentPurgeBudgetError{Model: model, Input: input, Limit: limit}
		}
		return body, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	if clamped, err := parseClientRequest(format, encoded, model); err == nil && clamped.MaxTokens > 0 && input+clamped.MaxTokens+256 > limit {
		return nil, &agentPurgeBudgetError{Model: model, Input: input, Limit: limit}
	}
	return encoded, nil
}

var agentPurgeRuntimeCache = struct {
	sync.RWMutex
	database     *sql.DB
	settingsGen  uint64
	userGen      uint64
	policyLoaded bool
	policy       agentPurgePolicy
	users        map[string]userAgentPurgeConfig
}{}

func loadAgentPurgePolicy() agentPurgePolicy {
	if db != nil {
		sGen := settingsCacheGen.Load()
		agentPurgeRuntimeCache.RLock()
		if agentPurgeRuntimeCache.database == db && agentPurgeRuntimeCache.settingsGen == sGen && agentPurgeRuntimeCache.policyLoaded {
			p := agentPurgeRuntimeCache.policy
			agentPurgeRuntimeCache.RUnlock()
			return p
		}
		agentPurgeRuntimeCache.RUnlock()

		policy := loadAgentPurgePolicyUncached()
		agentPurgeRuntimeCache.Lock()
		nowSGen := settingsCacheGen.Load()
		if agentPurgeRuntimeCache.database != db || agentPurgeRuntimeCache.settingsGen != nowSGen {
			agentPurgeRuntimeCache.database = db
			agentPurgeRuntimeCache.settingsGen = nowSGen
			agentPurgeRuntimeCache.policyLoaded = false
		}
		if nowSGen == sGen {
			agentPurgeRuntimeCache.policy = policy
			agentPurgeRuntimeCache.policyLoaded = true
		}
		agentPurgeRuntimeCache.Unlock()
		return policy
	}
	return loadAgentPurgePolicyUncached()
}

func loadAgentPurgePolicyUncached() agentPurgePolicy {
	policy := agentPurgePolicy{Pairs: []agentPurgePair{}}
	raw, err := settingsGet(agentPurgePolicySetting)
	if err != nil || strings.TrimSpace(raw) == "" {
		return policy
	}
	if json.Unmarshal([]byte(raw), &policy) != nil {
		return agentPurgePolicy{Pairs: []agentPurgePair{}}
	}
	policy.Pairs = normalizeAgentPurgePairs(policy.Pairs)
	return policy
}

func loadUserAgentPurgeConfig(sub string) userAgentPurgeConfig {
	cfg := userAgentPurgeConfig{PersonaID: agentpurge.PersonaID, Pairs: []agentPurgePair{}, Clients: []string{}}
	sub = strings.TrimSpace(sub)
	if sub == "" || db == nil {
		return cfg
	}
	uGen := userConfigsCacheGen.Load()
	agentPurgeRuntimeCache.RLock()
	if agentPurgeRuntimeCache.database == db && agentPurgeRuntimeCache.userGen == uGen && agentPurgeRuntimeCache.users != nil {
		if cached, ok := agentPurgeRuntimeCache.users[sub]; ok {
			agentPurgeRuntimeCache.RUnlock()
			return cached
		}
	}
	agentPurgeRuntimeCache.RUnlock()

	var raw string
	err := roDB().QueryRow(`SELECT config_json FROM user_agent_purge_configs WHERE sub=?`, sub).Scan(&raw)
	if err == nil {
		if json.Unmarshal([]byte(raw), &cfg) != nil {
			cfg = userAgentPurgeConfig{PersonaID: agentpurge.PersonaID, Pairs: []agentPurgePair{}, Clients: []string{}}
		} else {
			cfg.Pairs = normalizeAgentPurgePairs(cfg.Pairs)
			cfg.Mode = normalizeAgentPurgeMode(cfg.Mode)
			cfg.PersonaID = agentpurge.NormalizePersonaID(cfg.PersonaID)
		}
	}

	agentPurgeRuntimeCache.Lock()
	nowUGen := userConfigsCacheGen.Load()
	if agentPurgeRuntimeCache.database != db || agentPurgeRuntimeCache.userGen != nowUGen || agentPurgeRuntimeCache.users == nil {
		agentPurgeRuntimeCache.database = db
		agentPurgeRuntimeCache.userGen = nowUGen
		agentPurgeRuntimeCache.users = make(map[string]userAgentPurgeConfig, 32)
	}
	if nowUGen == uGen {
		if len(agentPurgeRuntimeCache.users) >= 8192 {
			clear(agentPurgeRuntimeCache.users)
		}
		agentPurgeRuntimeCache.users[sub] = cfg
	}
	agentPurgeRuntimeCache.Unlock()
	return cfg
}

func loadAgentPurgeRequestState(sub string) *agentPurgeRequestState {
	if strings.TrimSpace(sub) == "" {
		return nil
	}
	policy := loadAgentPurgePolicy()
	if !policy.Enabled || len(policy.Pairs) == 0 {
		return &agentPurgeRequestState{policy: policy}
	}
	return &agentPurgeRequestState{policy: policy, user: loadUserAgentPurgeConfig(sub)}
}

func normalizeAgentPurgeMode(mode string) string {
	switch mode {
	case "replace", "strict":
		return mode
	default:
		return "append"
	}
}

func normalizeAgentPurgeModel(model string) string {
	return strings.TrimSpace(model)
}

func normalizeAgentPurgePairs(pairs []agentPurgePair) []agentPurgePair {
	seen := make(map[string]bool, len(pairs))
	out := make([]agentPurgePair, 0, len(pairs))
	for _, pair := range pairs {
		pair.Model = strings.TrimSpace(pair.Model)
		if pair.Model == "" || len(pair.Model) > 256 || pair.UpstreamID <= 0 {
			continue
		}
		key := fmt.Sprintf("%d:%s", pair.UpstreamID, normalizeAgentPurgeModel(pair.Model))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, pair)
	}
	sort.Slice(out, func(i, j int) bool {
		if strings.ToLower(out[i].Model) != strings.ToLower(out[j].Model) {
			return strings.ToLower(out[i].Model) < strings.ToLower(out[j].Model)
		}
		return out[i].UpstreamID < out[j].UpstreamID
	})
	return out
}

func agentPurgePairKey(upstreamID int64, model string) string {
	return fmt.Sprintf("%d:%s", upstreamID, normalizeAgentPurgeModel(model))
}

func agentPurgeModelMatches(pairModel, model string) bool {
	if strings.TrimSpace(pairModel) == strings.TrimSpace(model) {
		return true
	}
	spec := parseModelRequestSpec(model)
	return spec.BaseModel != "" && strings.TrimSpace(pairModel) == strings.TrimSpace(spec.BaseModel)
}

func agentPurgeEnabledForTask(state *agentPurgeRequestState, userSub string, task *relayTask) bool {
	if state == nil || task == nil || userSub == "" ||
		!state.policy.Enabled || len(state.policy.Pairs) == 0 ||
		!state.user.Enabled || task.nativeOnly {
		return false
	}
	_, available := agentpurge.Lookup(state.user.PersonaID)
	return available
}

func agentPurgeAppliesToModel(task *relayTask) bool {
	if task == nil || !agentPurgeEnabledForTask(task.agentPurgeState, task.userSub, task) {
		return false
	}
	return agentPurgeModelAuthorized(task.agentPurgeState, task.modelRequest())
}

// agentPurgeEnabledForSub reports whether the user actually activated a persona,
// independent of the requested model. Models outside the administrator's
// authorization keep the plain request and normal routing; the persona is
// never applied to them.
func agentPurgeEnabledForSub(state *agentPurgeRequestState, userSub string) bool {
	if state == nil || userSub == "" || !state.policy.Enabled || !state.user.Enabled {
		return false
	}
	_, available := agentpurge.Lookup(state.user.PersonaID)
	return available
}

// agentPurgeModelAuthorized reports whether the administrator authorized at
// least one upstream for this model.
func agentPurgeModelAuthorized(state *agentPurgeRequestState, model string) bool {
	if state == nil {
		return false
	}
	for _, pair := range state.policy.Pairs {
		if agentPurgeModelMatches(pair.Model, model) {
			return true
		}
	}
	return false
}

func agentPurgeAllowsUpstream(state *agentPurgeRequestState, model string, up *Upstream) bool {
	if state == nil || up == nil || up.ID <= 0 {
		return false
	}
	for _, allowed := range state.policy.Pairs {
		if allowed.UpstreamID == up.ID && agentPurgeModelMatches(allowed.Model, model) {
			return true
		}
	}
	return false
}

func shouldApplyAgentPurge(state *agentPurgeRequestState, userSub string, up *Upstream, task *relayTask) bool {
	return agentPurgeEnabledForTask(state, userSub, task) && agentPurgeAllowsUpstream(state, task.modelRequest(), up)
}

// Seed the same exclusion map used by affinity, key pools and retries. Never
// fall back to an unauthorized channel when the selected persona is active.
func restrictAgentPurgeUpstreams(task *relayTask, tried map[int64]bool) error {
	snapshot, err := getRoutingSnapshot()
	if err != nil {
		return err
	}
	model := task.modelRequest()
	allowed := make(map[int64]bool)
	for _, pair := range task.agentPurgeState.policy.Pairs {
		if agentPurgeModelMatches(pair.Model, model) {
			allowed[pair.UpstreamID] = true
		}
	}
	for i := range snapshot.upstreams {
		up := &snapshot.upstreams[i]
		if !allowed[up.ID] {
			tried[up.ID] = true
		}
	}
	return nil
}

func currentAgentPurgePair(pair agentPurgePair) (*Upstream, bool) {
	up, err := dbGetUpstream(pair.UpstreamID)
	if err != nil || up == nil || !up.Enabled || up.Weight <= 0 || !upstreamServesOverviewModel(up, pair.Model) {
		return nil, false
	}
	return up, true
}

func buildAgentPurgePairOptions() ([]agentPurgePairOption, error) {
	overview, err := buildModelOverview()
	if err != nil {
		return nil, err
	}
	out := make([]agentPurgePairOption, 0)
	for _, model := range overview.Models {
		for _, source := range model.Sources {
			if source.UpstreamID <= 0 {
				continue
			}
			out = append(out, agentPurgePairOption{
				Model: model.Model, UpstreamID: source.UpstreamID,
				UpstreamName: source.Name, UpstreamType: source.Type,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if strings.ToLower(out[i].Model) != strings.ToLower(out[j].Model) {
			return strings.ToLower(out[i].Model) < strings.ToLower(out[j].Model)
		}
		if strings.ToLower(out[i].UpstreamName) != strings.ToLower(out[j].UpstreamName) {
			return strings.ToLower(out[i].UpstreamName) < strings.ToLower(out[j].UpstreamName)
		}
		return out[i].UpstreamID < out[j].UpstreamID
	})
	return out, nil
}

func saveAgentPurgePolicy(policy agentPurgePolicy) error {
	current := loadAgentPurgePolicy()
	policy.Revision = current.Revision + 1
	policy.Pairs = normalizeAgentPurgePairs(policy.Pairs)
	encoded, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	return settingsSet(agentPurgePolicySetting, string(encoded))
}

func saveUserAgentPurgeConfig(sub string, cfg userAgentPurgeConfig) error {
	if strings.TrimSpace(sub) == "" {
		return errors.New("缺少用户身份")
	}
	cfg.Pairs = nil   // Discard legacy user channel selections on the next save.
	cfg.Clients = nil // User-Agent and legacy client selections no longer limit persona application.
	cfg.Mode = normalizeAgentPurgeMode(cfg.Mode)
	cfg.PersonaID = agentpurge.NormalizePersonaID(cfg.PersonaID)
	if _, ok := agentpurge.Lookup(cfg.PersonaID); !ok {
		return errors.New("请选择已内置的提示词模板")
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO user_agent_purge_configs(sub,config_json,updated_at) VALUES(?,?,CURRENT_TIMESTAMP)
		ON CONFLICT(sub) DO UPDATE SET config_json=excluded.config_json,updated_at=CURRENT_TIMESTAMP`, sub, string(encoded))
	return err
}

func buildUserAgentPurgeView(sub string, ak ApiKey) (gin.H, error) {
	policy := loadAgentPurgePolicy()
	cfg := loadUserAgentPurgeConfig(sub)
	persona, personaAvailable := agentpurge.Lookup(cfg.PersonaID)
	models := make([]string, 0, len(policy.Pairs))
	seen := make(map[string]bool)
	if policy.Enabled {
		for _, pair := range policy.Pairs {
			if !ak.allowsModel(pair.Model) || seen[pair.Model] {
				continue
			}
			_, ok := currentAgentPurgePair(pair)
			if !ok {
				continue
			}
			seen[pair.Model] = true
			models = append(models, pair.Model)
		}
	}
	sort.Strings(models)
	return gin.H{
		"enabled":           policy.Enabled,
		"user_enabled":      cfg.Enabled && personaAvailable,
		"models":            models,
		"persona_id":        cfg.PersonaID,
		"persona_available": personaAvailable,
		"personas":          agentpurge.Personas(),
		"prompt_name":       persona.Name,
		"prompt_source":     persona.Source,
		"prompt":            persona.Text,
		"mode":              normalizeAgentPurgeMode(cfg.Mode),
		"revision":          policy.Revision,
	}, nil
}

func registerAgentPurgeAdminRoutes(auth *gin.RouterGroup) {
	auth.GET("/agent-purge/license", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(agentpurge.License+"\n\n"+agentpurge.Notice))
	})
	auth.GET("/agent-purge/policy", func(c *gin.Context) {
		options, err := buildAgentPurgePairOptions()
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "读取可用模型与上游失败"})
			return
		}
		policy := loadAgentPurgePolicy()
		selected := make(map[string]bool, len(policy.Pairs))
		for _, pair := range policy.Pairs {
			selected[agentPurgePairKey(pair.UpstreamID, pair.Model)] = true
		}
		for i := range options {
			options[i].Enabled = selected[agentPurgePairKey(options[i].UpstreamID, options[i].Model)]
		}
		c.JSON(http.StatusOK, gin.H{"enabled": policy.Enabled, "revision": policy.Revision, "pairs": options})
	})

	auth.PUT("/agent-purge/policy", func(c *gin.Context) {
		var req struct {
			Enabled  *bool            `json:"enabled"`
			Revision *int64           `json:"revision"`
			Pairs    []agentPurgePair `json:"pairs"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请提交功能开关和上游模型授权列表"})
			return
		}
		agentPurgeConfigMu.Lock()
		defer agentPurgeConfigMu.Unlock()
		current := loadAgentPurgePolicy()
		if req.Revision == nil || *req.Revision != current.Revision {
			c.JSON(http.StatusConflict, gin.H{"error": "授权已被其他管理员修改，请刷新后重试"})
			return
		}
		if err := validateAgentPurgePairs(req.Pairs); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		pairs := normalizeAgentPurgePairs(req.Pairs)
		for _, pair := range pairs {
			if _, ok := currentAgentPurgePair(pair); !ok {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("模型 %s 当前不属于上游 #%d 的可用模型", pair.Model, pair.UpstreamID)})
				return
			}
		}
		if err := saveAgentPurgePolicy(agentPurgePolicy{Enabled: *req.Enabled, Pairs: pairs}); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存人设功能策略失败"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "revision": loadAgentPurgePolicy().Revision})
	})
}

func registerUserAgentPurgeRoutes(userAPI *gin.RouterGroup) {
	userAPI.GET("/agent-purge", func(c *gin.Context) {
		user := c.MustGet("xauthUser").(xauthUserRecord)
		ak := c.MustGet("xauthKey").(ApiKey)
		view, err := buildUserAgentPurgeView(user.Sub, ak)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "加载个性化提示词设置失败"})
			return
		}
		c.JSON(http.StatusOK, view)
	})

	userAPI.PUT("/agent-purge", func(c *gin.Context) {
		user := c.MustGet("xauthUser").(xauthUserRecord)
		ak := c.MustGet("xauthKey").(ApiKey)
		var req struct {
			Enabled   bool             `json:"enabled"`
			Mode      string           `json:"mode"`
			PersonaID *string          `json:"persona_id"`
			Revision  *int64           `json:"revision"`
			Pairs     []agentPurgePair `json:"pairs"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "设置格式无效"})
			return
		}
		if err := validateAgentPurgePairs(req.Pairs); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "模型与上游设置无效"})
			return
		}
		agentPurgeConfigMu.Lock()
		defer agentPurgeConfigMu.Unlock()
		policy := loadAgentPurgePolicy()
		personaID := loadUserAgentPurgeConfig(user.Sub).PersonaID
		if req.PersonaID != nil {
			personaID = agentpurge.NormalizePersonaID(*req.PersonaID)
		}
		if _, ok := agentpurge.Lookup(personaID); !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请选择已内置的提示词模板"})
			return
		}
		if req.Revision == nil || *req.Revision != policy.Revision {
			c.JSON(http.StatusConflict, gin.H{"error": "管理员已修改授权，请刷新后重新确认"})
			return
		}
		if req.Mode != "append" && req.Mode != "replace" && req.Mode != "strict" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请选择有效的提示词处理模式"})
			return
		}
		if !policy.Enabled {
			c.JSON(http.StatusForbidden, gin.H{"error": "站点尚未开放个性化提示词"})
			return
		}
		allowed := make(map[string]agentPurgePair, len(policy.Pairs))
		for _, pair := range policy.Pairs {
			allowed[agentPurgePairKey(pair.UpstreamID, pair.Model)] = pair
		}
		pairs := normalizeAgentPurgePairs(req.Pairs)
		for _, pair := range pairs {
			key := agentPurgePairKey(pair.UpstreamID, pair.Model)
			allowedPair, ok := allowed[key]
			if !ok || !ak.allowsModel(allowedPair.Model) {
				c.JSON(http.StatusForbidden, gin.H{"error": "所选模型或上游不在管理员授权范围内"})
				return
			}
			if _, active := currentAgentPurgePair(allowedPair); !active {
				c.JSON(http.StatusForbidden, gin.H{"error": "所选上游或模型当前不可用，请刷新后重试"})
				return
			}
		}
		if err := saveUserAgentPurgeConfig(user.Sub, userAgentPurgeConfig{
			Enabled: req.Enabled, Mode: req.Mode, PersonaID: personaID, Revision: policy.Revision,
		}); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存个性化提示词设置失败"})
			return
		}
		view, _ := buildUserAgentPurgeView(user.Sub, ak)
		c.JSON(http.StatusOK, view)
	})
}

func validateAgentPurgePairs(pairs []agentPurgePair) error {
	if len(pairs) > 20000 {
		return errors.New("模型与上游组合过多")
	}
	for _, pair := range pairs {
		if pair.UpstreamID <= 0 || strings.TrimSpace(pair.Model) == "" || len(pair.Model) > 256 || strings.ContainsAny(pair.Model, "\r\n\t\x00") {
			return errors.New("请选择有效的站点模型与上游组合")
		}
	}
	return nil
}

func migrateAgentPurgeSchema() error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS user_agent_purge_configs (
        sub TEXT PRIMARY KEY,
        config_json TEXT NOT NULL DEFAULT '{}',
        updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
    )`)
	return err
}

func (task *relayTask) pickUpstream(skey string, tried map[int64]bool, triedKeys map[string]bool) (*Upstream, error) {
	if agentPurgeAppliesToModel(task) {
		if err := restrictAgentPurgeUpstreams(task, tried); err != nil {
			return nil, err
		}
	}
	return pickSessionModelUpstream(task.format, task.modelRequest(), skey, tried, triedKeys, task.nativeOnly, task.canon)
}
