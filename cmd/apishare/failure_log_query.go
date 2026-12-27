package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Read a projection of the stored JSON. Never retain or send headers, bodies
// or raw requests with list results. Disk I/O does not hold the writer lock.
func (file *failureLogFile) metadata(dir string) (*failureLogRecord, error) {
	file.mu.Lock()
	defer file.mu.Unlock()
	if file.record != nil {
		return file.record, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, file.name))
	if err != nil {
		return nil, err
	}
	row, err := decodeFailureMetadata(data)
	if err != nil {
		return nil, err
	}
	row.Name = file.name
	file.record = row
	return row, nil
}

func decodeFailureMetadata(data []byte) (*failureLogRecord, error) {
	var entry struct {
		Time      time.Time `json:"time"`
		RequestID string    `json:"request_id"`
		Duration  int64     `json:"duration_ms"`
		Status    int       `json:"gateway_status"`
		Request   struct {
			Model string `json:"model"`
			Route string `json:"route"`
		} `json:"request"`
		Upstream struct {
			ChannelID int64  `json:"channel_id"`
			Channel   string `json:"channel"`
			Kind      string `json:"failure_kind"`
			ErrorType string `json:"error_type"`
			Summary   string `json:"summary"`
		} `json:"upstream"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, err
	}
	up := entry.Upstream
	if up.Kind == "" {
		up.Kind = up.ErrorType
	}
	return &failureLogRecord{
		Size: int64(len(data)), Time: entry.Time, RequestID: entry.RequestID,
		Duration: entry.Duration, Status: entry.Status, Model: entry.Request.Model, Route: entry.Request.Route,
		ChannelID: up.ChannelID, Channel: up.Channel, Kind: up.Kind, Summary: up.Summary,
	}, nil
}

// A cold store can contain thousands of individual files. Bound disk reads,
// preserve the snapshot order, and stop promptly when a filter supersedes us.
func (s *failureLogStore) readMetadata(ctx context.Context, files []*failureLogFile) []*failureLogRecord {
	rows := make([]*failureLogRecord, len(files))
	workers := min(8, len(files))
	var readers sync.WaitGroup
	for worker := range workers {
		readers.Go(func() {
			for i := worker; i < len(files) && ctx.Err() == nil; i += workers {
				// Missing or unreadable files are counted in skipped below.
				rows[i], _ = files[i].metadata(s.dir)
			}
		})
	}
	readers.Wait()
	return rows
}

type failureFilter struct {
	start, end                                   time.Time
	view, group, model, channel, kind, requestID string
}

func parseFailureFilter(values url.Values) (failureFilter, error) {
	q := failureFilter{
		view: values.Get("view"), group: values.Get("group"), model: strings.TrimSpace(values.Get("model")),
		channel: strings.ToLower(strings.TrimSpace(values.Get("channel"))), kind: strings.TrimSpace(values.Get("kind")),
		requestID: strings.TrimSpace(values.Get("request_id")),
	}
	if q.view != "" && q.view != "groups" && q.view != "records" {
		return q, errors.New("无效的诊断视图")
	}
	if q.group != "" && (q.view == "groups" || !failureLogFilename.MatchString(q.group)) {
		return q, errors.New("无效的诊断分组")
	}
	for name, dest := range map[string]*time.Time{"start": &q.start, "end": &q.end} {
		if raw := values.Get(name); raw != "" {
			ts, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return q, errors.New("时间范围格式不正确")
			}
			*dest = ts
		}
	}
	if !q.start.IsZero() && !q.end.IsZero() && q.start.After(q.end) {
		return q, errors.New("开始时间不能晚于结束时间")
	}
	return q, nil
}

func (q failureFilter) matches(row *failureLogRecord) bool {
	return (q.start.IsZero() || row.Time.Unix() >= q.start.Unix()) &&
		(q.end.IsZero() || row.Time.Unix() <= q.end.Unix()) &&
		(q.model == "" || row.Model == q.model) &&
		(q.channel == "" || strings.Contains(strings.ToLower(row.Channel), q.channel) || q.channel == "#"+strconv.FormatInt(row.ChannelID, 10)) &&
		(q.kind == "" || row.Kind == q.kind) &&
		(q.requestID == "" || row.RequestID == q.requestID)
}

// Distinguish different errors of the same kind. The latest file name is a
// drill-down handle, so an error message never has to travel in a query URL.
type failureGroupKey struct {
	hour                 int64
	model, kind, summary string
	status               int
}

func (row *failureLogRecord) groupKey() failureGroupKey {
	return failureGroupKey{row.Time.Truncate(time.Hour).Unix(), row.Model, row.Kind, strings.Join(strings.Fields(row.Summary), " "), row.Status}
}

type failureLogPage struct {
	Items   []failureLogRecord `json:"items"`
	Total   int                `json:"total"`
	Matched int                `json:"matched"`
	Stored  int                `json:"stored"`
	Skipped int                `json:"skipped"`
	Offset  int                `json:"offset"`
	Kinds   []string           `json:"kinds,omitempty"`
}

func (s *failureLogStore) query(ctx context.Context, q failureFilter, offset, limit int) (failureLogPage, error) {
	page := failureLogPage{Items: []failureLogRecord{}}
	if s == nil {
		return page, nil
	}
	s.mu.Lock()
	files := slices.Clone(s.files)
	s.mu.Unlock()
	page.Stored = len(files)
	var group failureGroupKey
	if q.group != "" {
		i := slices.IndexFunc(files, func(f *failureLogFile) bool { return f.name == q.group })
		if i < 0 {
			return page, os.ErrNotExist
		}
		row, err := files[i].metadata(s.dir)
		if err != nil {
			return page, err
		}
		group = row.groupKey()
	}
	rows := s.readMetadata(ctx, files)
	kinds := map[string]bool{}
	groups := map[failureGroupKey]int{}
	for i := len(files) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		row := rows[i]
		if row == nil {
			page.Skipped++
			continue
		}
		if row.Kind != "" && !kinds[row.Kind] {
			kinds[row.Kind] = true
			page.Kinds = append(page.Kinds, row.Kind)
		}
		if !q.matches(row) || q.group != "" && row.groupKey() != group {
			continue
		}
		page.Matched++
		if q.view != "groups" {
			if page.Matched > offset && len(page.Items) < limit {
				page.Items = append(page.Items, *row)
			}
			continue
		}
		key := row.groupKey()
		if index, ok := groups[key]; ok {
			latest := &page.Items[index]
			count := latest.Count
			if row.Time.After(latest.Time) {
				*latest = *row
			}
			latest.Count = count + 1
		} else {
			groups[key] = len(page.Items)
			sample := *row
			sample.Count = 1
			page.Items = append(page.Items, sample)
		}
	}
	sort.Strings(page.Kinds)
	page.Total = page.Matched
	page.Offset = offset
	if q.view == "groups" {
		sort.SliceStable(page.Items, func(i, j int) bool {
			a, b := page.Items[i], page.Items[j]
			if a.Count != b.Count {
				return a.Count > b.Count
			}
			return a.Time.After(b.Time)
		})
		page.Total = len(page.Items)
		start := min(offset, page.Total)
		page.Items = page.Items[start:min(start+limit, page.Total)]
	}
	return page, nil
}
