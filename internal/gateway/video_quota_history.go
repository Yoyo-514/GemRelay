package gateway

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/cookies"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
)

const (
	videoHistoryDefaultHours = 8
	videoHistoryMaxHours     = 48
	videoHistoryListLimit    = 40
	videoHistoryCacheLimit   = 5000
	videoHistoryReadInterval = 150 * time.Millisecond
)

type VideoQuotaHistory struct {
	Now               int64               `json:"now"`
	WindowSeconds     int64               `json:"window_seconds"`
	Accounts          []VideoAccountQuota `json:"accounts"`
	Note              string              `json:"note"`
	HistoryIncomplete string              `json:"history_incomplete,omitempty"`
}

type VideoAccountQuota struct {
	ID                int64             `json:"id"`
	Label             string            `json:"label"`
	Status            string            `json:"status"`
	VideosInWindow    int               `json:"videos_last_5h"`
	WindowStarted     int64             `json:"window_started_at,omitempty"`
	LastVideoAt       int64             `json:"last_video_at,omitempty"`
	LastRefusalAt     int64             `json:"last_refusal_at,omitempty"`
	ResetAt           int64             `json:"reset_at,omitempty"`
	ResetSource       string            `json:"reset_source,omitempty"`
	Events            []VideoQuotaEvent `json:"events,omitempty"`
	HistoryIncomplete bool              `json:"history_incomplete,omitempty"`
	Error             string            `json:"error,omitempty"`
}

type VideoQuotaEvent struct {
	At      int64  `json:"at"`
	Kind    string `json:"kind"`
	CID     string `json:"cid"`
	Title   string `json:"title,omitempty"`
	ResetAt int64  `json:"reset_at,omitempty"`
}

// GetVideoQuotaHistory 仅从已留存的会话历史估算视频额度；不触发生成或下载。
func GetVideoQuotaHistory(ctx context.Context, hours int) VideoQuotaHistory {
	if hours < 1 || hours > videoHistoryMaxHours {
		hours = videoHistoryDefaultHours
	}
	now := time.Now()
	report := VideoQuotaHistory{
		Now: now.Unix(), WindowSeconds: int64(videoQuotaWindow / time.Second),
		Accounts: []VideoAccountQuota{},
		Note:     "History-based estimate for a shared five-hour compute window; it does not give an exact remaining video or weekly quota.",
	}
	rt := config.Runtime()
	if temporaryChatEligible(rt) || rt.AutoDeleteConversation {
		report.HistoryIncomplete = "temporary_chat or auto_delete_conversation is on; video turns may be missing from account history"
	}
	for _, a := range pool.AccountList() {
		if ctx.Err() != nil {
			break
		}
		if a.Status == "enabled" {
			report.Accounts = append(report.Accounts, readAccountVideoQuota(ctx, a, now, time.Duration(hours)*time.Hour))
		}
	}
	return report
}

func readAccountVideoQuota(ctx context.Context, a pool.CookieAccount, now time.Time, lookback time.Duration) VideoAccountQuota {
	q := VideoAccountQuota{ID: a.ID, Label: pool.AccountDisplayName(&a)}
	fail := func(err error) VideoAccountQuota {
		q.Status, q.Error = "error", err.Error()
		return q
	}
	proxy, ok, err := pool.AcquireSlot(a.ProxyID)
	if !ok {
		return fail(fmt.Errorf("no outbound slot: %w", err))
	}
	xsrf, err := gemini.GetXSRF(a.Cookie, proxy.URL, a.AuthUser)
	pool.ReleaseSlot(proxy.ID)
	if err != nil {
		return fail(err)
	}
	sapisid := cookies.SAPISID(a.Cookie)
	var activity []gemini.ConversationActivity
	if err := onVideoHistoryExit(ctx, proxy, func() error {
		var readErr error
		activity, readErr = gemini.ListConversationActivity(videoHistoryListLimit, a.Cookie, sapisid, xsrf, proxy.URL, a.AuthUser)
		return readErr
	}); err != nil {
		return fail(err)
	}

	scanSince := now.Add(-max(lookback, videoQuotaWindow)).Unix()
	scope := accountQuotaKey(a, proxy.URL)
	var nextRead time.Time
	if len(activity) >= videoHistoryListLimit {
		activity = activity[:videoHistoryListLimit]
		q.HistoryIncomplete = activity[len(activity)-1].UpdatedAt >= scanSince
	}
	for _, summary := range activity {
		if summary.UpdatedAt < scanSince {
			continue
		}
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		key := videoHistoryKey{scope, proxy.ID, summary.ID}
		events, err := loadVideoHistory(ctx, videoHistoryVersion{key, summary.UpdatedAt}, func() ([]VideoQuotaEvent, error) {
			if delay := time.Until(nextRead); delay > 0 {
				timer := time.NewTimer(delay)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-timer.C:
				}
			}
			var turns []gemini.VideoTurn
			if err := onVideoHistoryExit(ctx, proxy, func() error {
				nextRead = time.Now().Add(videoHistoryReadInterval)
				var readErr error
				turns, readErr = gemini.ReadVideoTurns(summary.ID, a.Cookie, sapisid, xsrf, proxy.URL, a.AuthUser)
				return readErr
			}); err != nil {
				return nil, err
			}
			var events []VideoQuotaEvent
			for _, turn := range turns {
				if turn.ConversationID != summary.ID || turn.At == 0 {
					continue
				}
				switch turn.Kind {
				case "video", "quota_refused", "policy_refused", "pending":
					events = append(events, VideoQuotaEvent{At: turn.At, Kind: turn.Kind, CID: turn.ConversationID, ResetAt: turn.ResetAt})
				}
			}
			return events, nil
		})
		if err != nil {
			q.HistoryIncomplete = true
			if q.Error == "" {
				q.Error = err.Error()
			}
			continue
		}
		for _, event := range events {
			if event.At >= scanSince {
				event.Title = summary.Title
				q.Events = append(q.Events, event)
			}
		}
	}
	sort.SliceStable(q.Events, func(i, j int) bool { return q.Events[i].At < q.Events[j].At })
	summarizeVideoQuota(&q, now)
	displaySince := now.Add(-lookback).Unix()
	first := sort.Search(len(q.Events), func(i int) bool { return q.Events[i].At >= displaySince })
	q.Events = q.Events[first:]
	return q
}

func onVideoHistoryExit(ctx context.Context, p pool.Proxy, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := pool.AcquireOriginalExit(p.ID, p.URL); err != nil {
		return fmt.Errorf("no outbound slot: %w", err)
	}
	defer pool.ReleaseSlot(p.ID)
	return fn()
}

func summarizeVideoQuota(q *VideoAccountQuota, now time.Time) {
	const window = int64(videoQuotaWindow / time.Second)
	var lastRefusal VideoQuotaEvent
	for _, ev := range q.Events {
		switch ev.Kind {
		case "video":
			q.LastVideoAt = ev.At
			if ev.At >= now.Unix()-window {
				q.VideosInWindow++
				if q.WindowStarted == 0 {
					q.WindowStarted = ev.At
				}
			}
		case "quota_refused":
			lastRefusal, q.LastRefusalAt = ev, ev.At
		}
	}
	q.Status = "available"
	if lastRefusal.At > q.LastVideoAt {
		reset, source := lastRefusal.ResetAt, "google"
		if reset == 0 || reset > lastRefusal.At+int64(videoQuotaMaxCooldown/time.Second) {
			reset, source = lastRefusal.At+window, "estimated"
			for _, ev := range q.Events {
				if ev.Kind == "video" && ev.At >= lastRefusal.At-window {
					reset = ev.At + window
					break
				}
			}
		}
		if reset > now.Unix() {
			q.Status, q.ResetAt, q.ResetSource = "exhausted", reset, source
			return
		}
	}
	if q.WindowStarted > 0 {
		q.ResetAt, q.ResetSource = q.WindowStarted+window, "estimated"
	}
}

type videoHistoryKey struct {
	quota   quotaKey
	proxyID int64
	cid     string
}

type videoHistoryVersion struct {
	key     videoHistoryKey
	updated int64
}

type videoHistoryEntry struct {
	updated int64
	events  []VideoQuotaEvent
}

type videoHistoryFlight struct {
	done   chan struct{}
	events []VideoQuotaEvent
	err    error
}

var videoHistoryCache = struct {
	sync.Mutex
	entries map[videoHistoryKey]videoHistoryEntry
	pending map[videoHistoryVersion]*videoHistoryFlight
}{entries: map[videoHistoryKey]videoHistoryEntry{}, pending: map[videoHistoryVersion]*videoHistoryFlight{}}

func loadVideoHistory(ctx context.Context, version videoHistoryVersion, read func() ([]VideoQuotaEvent, error)) ([]VideoQuotaEvent, error) {
	videoHistoryCache.Lock()
	if hit, ok := videoHistoryCache.entries[version.key]; ok && hit.updated == version.updated {
		videoHistoryCache.Unlock()
		return hit.events, nil
	}
	if flight, ok := videoHistoryCache.pending[version]; ok {
		videoHistoryCache.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-flight.done:
			return flight.events, flight.err
		}
	}
	flight := &videoHistoryFlight{done: make(chan struct{})}
	videoHistoryCache.pending[version] = flight
	videoHistoryCache.Unlock()

	events, err := read()
	cacheable := err == nil
	for _, event := range events {
		if event.Kind == "pending" {
			cacheable = false
			break
		}
	}
	videoHistoryCache.Lock()
	if old := videoHistoryCache.entries[version.key]; cacheable && old.updated <= version.updated {
		if len(videoHistoryCache.entries) >= videoHistoryCacheLimit {
			clear(videoHistoryCache.entries)
		}
		videoHistoryCache.entries[version.key] = videoHistoryEntry{version.updated, events}
	}
	flight.events, flight.err = events, err
	delete(videoHistoryCache.pending, version)
	close(flight.done)
	videoHistoryCache.Unlock()
	return events, err
}
