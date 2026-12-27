package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/gin-gonic/gin"
)

// dashboardTrendHours is the number of hourly buckets shown in the overview
// chart. The last bucket is the current, possibly partial, hour.
const dashboardTrendHours = 24

// Rankings return the leaders for both cost and requests so the client can
// switch metrics without a second round trip.
const dashboardRankLimit = 12

type dashboardMetric struct {
	Value  float64   `json:"value"`
	Change *float64  `json:"change"`
	Spark  []float64 `json:"spark"`
}

type dashboardHealth struct {
	RPM       float64 `json:"rpm"`
	TPM       int64   `json:"tpm"`
	ErrorRate float64 `json:"error_rate"`
	P50MS     int64   `json:"p50_ms"`
}

// The log API uses inclusive seconds, while the aggregate excludes end.Unix().
type dashboardRequestWindow struct {
	Start     string `json:"start"`
	End       string `json:"end"`
	Calls     int64  `json:"calls"`
	Successes int64  `json:"successes"`
}

func requestWindowForLogs(start, end time.Time, totals dashboardWindow) dashboardRequestWindow {
	return dashboardRequestWindow{
		Start: start.Format(time.RFC3339), End: end.Add(-time.Second).Format(time.RFC3339),
		Calls: totals.Calls, Successes: totals.Successes,
	}
}

type dashboardKPI struct {
	SuccessWindow dashboardRequestWindow `json:"success_window"`
	ErrorWindow   dashboardRequestWindow `json:"error_window"`
	RPM           dashboardMetric        `json:"rpm"`
	Cost          dashboardMetric        `json:"cost"`
	Requests      dashboardMetric        `json:"requests"`
	Success       dashboardMetric        `json:"success"`
	Health        dashboardHealth        `json:"health"`
}

type dashboardTrend struct {
	Labels       []string  `json:"labels"`
	CachedCost   []float64 `json:"cached_cost"`
	UncachedCost []float64 `json:"uncached_cost"`
	Success      []float64 `json:"success"`
	Failed       []float64 `json:"failed"`
	Cost         []float64 `json:"cost"`
	Calls        []int64   `json:"calls"`
	TotalCost    float64   `json:"total_cost"`
	TotalCalls   int64     `json:"total_calls"`
}

type dashboardCache struct {
	Read  int64   `json:"read"`
	Input int64   `json:"input"`
	Write int64   `json:"write"`
	Ratio float64 `json:"ratio"`
}

type dashboardRankEntry struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Cost        float64   `json:"cost"`
	Calls       int64     `json:"calls"`
	CostPrev    float64   `json:"cost_prev"`
	CallsPrev   int64     `json:"calls_prev"`
	SeriesCost  []float64 `json:"series_cost"`
	SeriesCalls []int64   `json:"series_calls"`
}

type dashboardRankings struct {
	Keys      []dashboardRankEntry `json:"keys"`
	Models    []dashboardRankEntry `json:"models"`
	Upstreams []dashboardRankEntry `json:"upstreams"`
}

type dashboardCacheEntry struct {
	Client   string  `json:"client"`
	Model    string  `json:"model"`
	Upstream string  `json:"upstream"`
	Calls    int64   `json:"calls"`
	Read     int64   `json:"read"`
	Input    int64   `json:"input"`
	Write    int64   `json:"write"`
	Ratio    float64 `json:"ratio"`
}

type dashboardData struct {
	CacheBreakdown []dashboardCacheEntry `json:"cache_breakdown"`
	GeneratedAt    string                `json:"generated_at"`
	KPI            dashboardKPI          `json:"kpi"`
	Trend          dashboardTrend        `json:"trend"`
	Cache          dashboardCache        `json:"cache"`
	Rankings       dashboardRankings     `json:"rankings"`
}

type dashboardWindow struct {
	Calls     int64
	Successes int64
	CostUSD   float64
}

func dashboardJSONTokens(expr string) string {
	return "CASE WHEN json_valid(billing_json) THEN CAST(json_extract(billing_json,'" + expr + "') AS INTEGER) ELSE 0 END"
}

const dashboardCachedCost = "CASE WHEN status BETWEEN 200 AND 299 AND json_valid(billing_json) THEN COALESCE(CAST(json_extract(billing_json,'$.cost.cache_read') AS REAL),0)+COALESCE(CAST(json_extract(billing_json,'$.cost.cache_write') AS REAL),0) ELSE 0 END"

func queryDashboardWindow(ctx context.Context, start, end time.Time) (dashboardWindow, error) {
	var item dashboardWindow
	err := roDB().QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN cost_usd ELSE 0 END),0)
		FROM call_logs WHERE unixepoch(created_at)>=? AND unixepoch(created_at)<?`,
		start.Unix(), end.Unix()).Scan(&item.Calls, &item.Successes, &item.CostUSD)
	return item, err
}

func queryDashboardP50(ctx context.Context, start, end time.Time) (int64, error) {
	const durationExpr = "CASE WHEN duration_ms>0 THEN duration_ms ELSE latency_ms END"
	var count int64
	if err := roDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM call_logs
		WHERE unixepoch(created_at)>=? AND unixepoch(created_at)<? AND status BETWEEN 200 AND 299 AND `+durationExpr+`>0`,
		start.Unix(), end.Unix()).Scan(&count); err != nil {
		return 0, err
	}
	if count == 0 {
		return 0, nil
	}
	var p50 int64
	err := roDB().QueryRowContext(ctx, `SELECT `+durationExpr+` FROM call_logs
		WHERE unixepoch(created_at)>=? AND unixepoch(created_at)<? AND status BETWEEN 200 AND 299 AND `+durationExpr+`>0
		ORDER BY 1 LIMIT 1 OFFSET ?`, start.Unix(), end.Unix(), count/2).Scan(&p50)
	return p50, err
}

func percentChange(current, previous float64) *float64 {
	if previous <= 0 {
		return nil
	}
	change := (current - previous) / previous * 100
	return &change
}

func ratePercent(successes, calls int64) float64 {
	if calls <= 0 {
		return 0
	}
	return float64(successes) / float64(calls) * 100
}

func queryDashboardCacheBreakdown(ctx context.Context, start time.Time) ([]dashboardCacheEntry, error) {
	end := start.Add(dashboardTrendHours * time.Hour)
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(NULLIF(client_id,''),'unknown'), model, upstream_name, COUNT(*),
 COALESCE(SUM(`+dashboardJSONTokens("$.usage.cache_read")+`),0) AS reads,
 COALESCE(SUM(`+dashboardJSONTokens("$.usage.input")+`),0) AS inputs,
 COALESCE(SUM(`+dashboardJSONTokens("$.usage.cache_write")+`),0) AS writes
 FROM call_logs WHERE unixepoch(created_at)>=? AND unixepoch(created_at)<? AND status BETWEEN 200 AND 299
 GROUP BY client_id, model, upstream_name HAVING reads+inputs+writes > 0
 ORDER BY reads+inputs+writes DESC, client_id, model, upstream_name LIMIT 20`, start.Unix(), end.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]dashboardCacheEntry, 0, 20)
	for rows.Next() {
		var e dashboardCacheEntry
		if err := rows.Scan(&e.Client, &e.Model, &e.Upstream, &e.Calls, &e.Read, &e.Input, &e.Write); err != nil {
			return nil, err
		}
		e.Ratio = ratePercent(e.Read, e.Read+e.Input+e.Write)
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

type dashboardBucket struct {
	hour         int64
	labels       []string
	cachedCost   []float64
	uncachedCost []float64
	success      []float64
	failed       []float64
	cost         []float64
	calls        []int64
	tokens       []int64
	cacheRead    []int64
	cacheInput   []int64
	cacheWrite   []int64
}

func queryDashboardBuckets(ctx context.Context, start time.Time, hours int) (*dashboardBucket, error) {
	bucket := &dashboardBucket{
		hour:         start.Unix() / 3600,
		labels:       make([]string, hours),
		cachedCost:   make([]float64, hours),
		uncachedCost: make([]float64, hours),
		success:      make([]float64, hours),
		failed:       make([]float64, hours),
		cost:         make([]float64, hours),
		calls:        make([]int64, hours),
		tokens:       make([]int64, hours),
		cacheRead:    make([]int64, hours),
		cacheInput:   make([]int64, hours),
		cacheWrite:   make([]int64, hours),
	}
	for i := 0; i < hours; i++ {
		bucket.labels[i] = start.Add(time.Duration(i) * time.Hour).Format("15:04")
	}
	end := start.Add(time.Duration(hours) * time.Hour)
	rows, err := roDB().QueryContext(ctx, `SELECT CAST(unixepoch(created_at)/3600 AS INTEGER) h,
		COUNT(*),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN cost_usd ELSE 0 END),0),
		COALESCE(SUM(`+dashboardCachedCost+`),0),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN `+dashboardJSONTokens("$.usage.cache_read")+` ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN `+dashboardJSONTokens("$.usage.input")+` ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN `+dashboardJSONTokens("$.usage.cache_write")+` ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status BETWEEN 200 AND 299 THEN prompt_tokens+completion_tokens ELSE 0 END),0)
		FROM call_logs WHERE unixepoch(created_at)>=? AND unixepoch(created_at)<? GROUP BY h`,
		start.Unix(), end.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var hour, calls, successes, tokens, cacheRead, cacheInput, cacheWrite int64
		var cost, cachedCost float64
		if err := rows.Scan(&hour, &calls, &successes, &cost, &cachedCost, &cacheRead, &cacheInput, &cacheWrite, &tokens); err != nil {
			return nil, err
		}
		index := hour - bucket.hour
		if index < 0 || index >= int64(hours) {
			continue
		}
		uncached := cost - cachedCost
		if uncached < 0 {
			uncached = 0
		}
		bucket.calls[index] = calls
		bucket.success[index] = float64(successes)
		bucket.failed[index] = float64(calls - successes)
		bucket.cost[index] = cost
		bucket.cachedCost[index] = cachedCost
		bucket.uncachedCost[index] = uncached
		bucket.tokens[index] = tokens
		bucket.cacheRead[index] = cacheRead
		bucket.cacheInput[index] = cacheInput
		bucket.cacheWrite[index] = cacheWrite
	}
	return bucket, rows.Err()
}

type dashboardRankDef struct {
	// idExpr and nameExpr are evaluated against call_logs aliased as "l".
	// Names prefer the current configuration so renamed keys and upstreams
	// keep a single leaderboard row while their history stays intact.
	idExpr    string
	nameExpr  string
	fromExpr  string
	emptyName string
}

var dashboardRankDefs = map[string]dashboardRankDef{
	"keys": {
		idExpr: "l.key_id", nameExpr: "COALESCE(NULLIF(k.name,''),l.key_name)",
		fromExpr: "call_logs l LEFT JOIN api_keys k ON k.id=l.key_id", emptyName: "未知密钥",
	},
	"models": {
		idExpr: "0", nameExpr: "l.model", fromExpr: "call_logs l", emptyName: "未知模型",
	},
	"upstreams": {
		idExpr: "l.upstream_id", nameExpr: "COALESCE(NULLIF(u.name,''),l.upstream_name)",
		fromExpr: "call_logs l LEFT JOIN upstreams u ON u.id=l.upstream_id", emptyName: "未分配上游",
	},
}

func dashboardRankKey(id int64, name string) string {
	return fmt.Sprintf("%d\x00%s", id, name)
}

func queryDashboardRanking(ctx context.Context, def dashboardRankDef, currentStart, previousStart, now time.Time, bucket *dashboardBucket, hours int) ([]dashboardRankEntry, error) {
	rows, err := roDB().QueryContext(ctx, `SELECT `+def.idExpr+` AS id, `+def.nameExpr+` AS name,
		COALESCE(SUM(CASE WHEN unixepoch(l.created_at)>=? THEN 1 ELSE 0 END),0) calls_cur,
		COALESCE(SUM(CASE WHEN unixepoch(l.created_at)>=? AND l.status BETWEEN 200 AND 299 THEN l.cost_usd ELSE 0 END),0) cost_cur,
		COALESCE(SUM(CASE WHEN unixepoch(l.created_at)<? THEN 1 ELSE 0 END),0) calls_prev,
		COALESCE(SUM(CASE WHEN unixepoch(l.created_at)<? AND l.status BETWEEN 200 AND 299 THEN l.cost_usd ELSE 0 END),0) cost_prev
		FROM `+def.fromExpr+` WHERE unixepoch(l.created_at)>=? GROUP BY 1,2`,
		currentStart.Unix(), currentStart.Unix(), currentStart.Unix(), currentStart.Unix(), previousStart.Unix())
	if err != nil {
		return nil, err
	}
	byKey := map[string]*dashboardRankEntry{}
	for rows.Next() {
		var item dashboardRankEntry
		if err := rows.Scan(&item.ID, &item.Name, &item.Calls, &item.Cost, &item.CallsPrev, &item.CostPrev); err != nil {
			rows.Close()
			return nil, err
		}
		if item.Name == "" {
			item.Name = def.emptyName
		}
		item.SeriesCost = make([]float64, hours)
		item.SeriesCalls = make([]int64, hours)
		if item.Calls == 0 && item.Cost == 0 {
			continue
		}
		copyItem := item
		byKey[dashboardRankKey(item.ID, item.Name)] = &copyItem
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = roDB().QueryContext(ctx, `SELECT `+def.idExpr+` AS id, `+def.nameExpr+` AS name,
		CAST(unixepoch(l.created_at)/3600 AS INTEGER) h, COUNT(*),
		COALESCE(SUM(CASE WHEN l.status BETWEEN 200 AND 299 THEN l.cost_usd ELSE 0 END),0)
		FROM `+def.fromExpr+` WHERE unixepoch(l.created_at)>=? AND unixepoch(l.created_at)<? GROUP BY 1,2,3`,
		currentStart.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, calls, hour int64
		var name string
		var cost float64
		if err := rows.Scan(&id, &name, &hour, &calls, &cost); err != nil {
			rows.Close()
			return nil, err
		}
		if name == "" {
			name = def.emptyName
		}
		item := byKey[dashboardRankKey(id, name)]
		if item == nil {
			continue
		}
		index := hour - bucket.hour
		if index < 0 || index >= int64(hours) {
			continue
		}
		item.SeriesCalls[index] += calls
		item.SeriesCost[index] += cost
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	all := make([]dashboardRankEntry, 0, len(byKey))
	for _, item := range byKey {
		all = append(all, *item)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Cost != all[j].Cost {
			return all[i].Cost > all[j].Cost
		}
		return all[i].Calls > all[j].Calls
	})
	byCost := make([]dashboardRankEntry, len(all))
	copy(byCost, all)
	sort.SliceStable(byCost, func(i, j int) bool {
		if byCost[i].Calls != byCost[j].Calls {
			return byCost[i].Calls > byCost[j].Calls
		}
		return byCost[i].Cost > byCost[j].Cost
	})
	seen := map[string]bool{}
	result := make([]dashboardRankEntry, 0, dashboardRankLimit*2)
	add := func(item dashboardRankEntry) {
		key := dashboardRankKey(item.ID, item.Name)
		if seen[key] {
			return
		}
		seen[key] = true
		result = append(result, item)
	}
	for i := 0; i < len(all) && i < dashboardRankLimit; i++ {
		add(all[i])
	}
	for i := 0; i < len(byCost) && i < dashboardRankLimit; i++ {
		add(byCost[i])
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Cost != result[j].Cost {
			return result[i].Cost > result[j].Cost
		}
		return result[i].Calls > result[j].Calls
	})
	return result, nil
}

func buildDashboard(ctx context.Context, now time.Time) (*dashboardData, error) {
	now = now.In(beijingLocation)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijingLocation)
	yesterdayStart := todayStart.AddDate(0, 0, -1)
	elapsed := now.Sub(todayStart)
	// Align the rolling window with the hourly buckets so the chart, cache
	// figures and rankings all describe exactly the same 24 hours.
	currentHour := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, beijingLocation)
	trendStart := currentHour.Add(-(dashboardTrendHours - 1) * time.Hour)
	last24h := trendStart
	prev24h := last24h.Add(-24 * time.Hour)
	lastHour := now.Add(-time.Hour)

	const rpmWindow = 5 * time.Minute
	minStart := prev24h
	if yesterdayStart.Before(minStart) {
		minStart = yesterdayStart
	}
	nowUnix := now.Unix()
	todayUnix := todayStart.Unix()
	yestStartUnix, yestEndUnix := yesterdayStart.Unix(), yesterdayStart.Add(elapsed).Unix()
	last24Unix, prev24Unix := last24h.Unix(), prev24h.Unix()
	rpm1Unix, rpm2Unix := now.Add(-rpmWindow).Unix(), now.Add(-2*rpmWindow).Unix()
	lastHourUnix := lastHour.Unix()
	lastMinUnix := now.Add(-time.Minute).Unix()

	var today, yesterday, recent24, previous24, recentRPM, previousRPM, lastHourStats dashboardWindow
	var tpm int64
	if err := roDB().QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN ts>=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ok THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ok THEN cost_usd ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? AND ok THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? AND ok THEN cost_usd ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ok THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ok THEN cost_usd ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? AND ok THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? AND ok THEN cost_usd ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ts<? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ok THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ts>=? AND ok THEN prompt_tokens+completion_tokens ELSE 0 END),0)
		FROM (
			SELECT unixepoch(created_at) AS ts, (status BETWEEN 200 AND 299) AS ok, cost_usd, prompt_tokens, completion_tokens
			FROM call_logs WHERE unixepoch(created_at)>=? AND unixepoch(created_at)<?
		)`,
		todayUnix, todayUnix, todayUnix,
		yestStartUnix, yestEndUnix, yestStartUnix, yestEndUnix, yestStartUnix, yestEndUnix,
		last24Unix, last24Unix, last24Unix,
		prev24Unix, last24Unix, prev24Unix, last24Unix, prev24Unix, last24Unix,
		rpm1Unix, rpm2Unix, rpm1Unix,
		lastHourUnix, lastHourUnix,
		lastMinUnix,
		minStart.Unix(), nowUnix,
	).Scan(
		&today.Calls, &today.Successes, &today.CostUSD,
		&yesterday.Calls, &yesterday.Successes, &yesterday.CostUSD,
		&recent24.Calls, &recent24.Successes, &recent24.CostUSD,
		&previous24.Calls, &previous24.Successes, &previous24.CostUSD,
		&recentRPM.Calls, &previousRPM.Calls,
		&lastHourStats.Calls, &lastHourStats.Successes,
		&tpm,
	); err != nil {
		return nil, err
	}
	rpmValue := float64(recentRPM.Calls) / rpmWindow.Minutes()
	previousRPMValue := float64(previousRPM.Calls) / rpmWindow.Minutes()
	p50, err := queryDashboardP50(ctx, lastHour, now)
	if err != nil {
		return nil, err
	}

	bucket, err := queryDashboardBuckets(ctx, trendStart, dashboardTrendHours)
	if err != nil {
		return nil, err
	}

	trend := dashboardTrend{
		Labels:       bucket.labels,
		CachedCost:   bucket.cachedCost,
		UncachedCost: bucket.uncachedCost,
		Success:      bucket.success,
		Failed:       bucket.failed,
		Cost:         bucket.cost,
		Calls:        bucket.calls,
	}
	rpmSpark := make([]float64, len(bucket.calls))
	successSpark := make([]float64, len(bucket.calls))
	callsSpark := make([]float64, len(bucket.calls))
	costSpark := make([]float64, len(bucket.calls))
	for i := range bucket.calls {
		rpmSpark[i] = float64(bucket.calls[i]) / 60
		callsSpark[i] = float64(bucket.calls[i])
		costSpark[i] = bucket.cost[i]
		if bucket.calls[i] > 0 {
			successSpark[i] = bucket.success[i] / float64(bucket.calls[i]) * 100
		}
		trend.TotalCalls += bucket.calls[i]
		trend.TotalCost += bucket.cost[i]
	}

	var cacheRead, cacheInput, cacheWrite int64
	for i := range bucket.cacheRead {
		cacheRead += bucket.cacheRead[i]
		cacheInput += bucket.cacheInput[i]
		cacheWrite += bucket.cacheWrite[i]
	}
	cacheTotal := cacheRead + cacheInput + cacheWrite
	cacheRatio := 0.0
	if cacheTotal > 0 {
		cacheRatio = float64(cacheRead) / float64(cacheTotal) * 100
	}

	breakdown, err := queryDashboardCacheBreakdown(ctx, trendStart)
	if err != nil {
		return nil, err
	}
	result := &dashboardData{
		CacheBreakdown: breakdown,
		GeneratedAt:    now.Format(time.RFC3339),
		KPI: dashboardKPI{
			SuccessWindow: requestWindowForLogs(last24h, now, recent24),
			ErrorWindow:   requestWindowForLogs(lastHour, now, lastHourStats),
			RPM: dashboardMetric{
				Value:  rpmValue,
				Change: percentChange(rpmValue, previousRPMValue),
				Spark:  rpmSpark,
			},
			Cost: dashboardMetric{
				Value:  today.CostUSD,
				Change: percentChange(today.CostUSD, yesterday.CostUSD),
				Spark:  costSpark,
			},
			Requests: dashboardMetric{
				Value:  float64(today.Calls),
				Change: percentChange(float64(today.Calls), float64(yesterday.Calls)),
				Spark:  callsSpark,
			},
			Success: dashboardMetric{
				Value:  ratePercent(recent24.Successes, recent24.Calls),
				Change: percentChange(ratePercent(recent24.Successes, recent24.Calls), ratePercent(previous24.Successes, previous24.Calls)),
				Spark:  successSpark,
			},
			Health: dashboardHealth{
				RPM:       rpmValue,
				TPM:       tpm,
				ErrorRate: ratePercent(lastHourStats.Calls-lastHourStats.Successes, lastHourStats.Calls),
				P50MS:     p50,
			},
		},
		Trend: trend,
		Cache: dashboardCache{
			Read:  cacheRead,
			Input: cacheInput,
			Write: cacheWrite,
			Ratio: cacheRatio,
		},
	}

	for name, def := range dashboardRankDefs {
		ranking, err := queryDashboardRanking(ctx, def, last24h, prev24h, now, bucket, dashboardTrendHours)
		if err != nil {
			return nil, err
		}
		switch name {
		case "keys":
			result.Rankings.Keys = ranking
		case "models":
			result.Rankings.Models = ranking
		case "upstreams":
			result.Rankings.Upstreams = ranking
		}
	}
	if result.Rankings.Keys == nil {
		result.Rankings.Keys = []dashboardRankEntry{}
	}
	if result.Rankings.Models == nil {
		result.Rankings.Models = []dashboardRankEntry{}
	}
	if result.Rankings.Upstreams == nil {
		result.Rankings.Upstreams = []dashboardRankEntry{}
	}
	return result, nil
}

func registerDashboardRoutes(auth *gin.RouterGroup) {
	auth.GET("/dashboard", func(c *gin.Context) {
		data, err := buildDashboard(c.Request.Context(), beijingNow())
		if err != nil {
			c.JSON(500, gin.H{"error": "无法读取仪表盘数据"})
			return
		}
		c.JSON(200, data)
	})
}
