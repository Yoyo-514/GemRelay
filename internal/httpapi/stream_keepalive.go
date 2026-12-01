package httpapi

import (
	"io"
	"net/http"
	"sync"
	"time"

	"gemrelay/internal/config"
)

// keepalive 串行写入 SSE 注释和正常增量；生成结束后收尾重新由请求线程独占。
type keepalive struct {
	mu       sync.Mutex
	timer    *time.Timer
	interval time.Duration
	next     time.Time
	ping     func()
	stopped  bool
}

func startKeepalive(ping func()) *keepalive {
	interval := time.Duration(config.Runtime().StreamKeepaliveSec) * time.Second
	if interval <= 0 {
		return nil
	}
	k := &keepalive{interval: interval, next: time.Now().Add(interval), ping: ping}
	k.mu.Lock()
	k.timer = time.AfterFunc(interval, k.tick)
	k.mu.Unlock()
	return k
}

func (k *keepalive) tick() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped {
		return
	}
	if remaining := time.Until(k.next); remaining > 0 {
		k.timer.Reset(remaining)
		return
	}
	k.ping()
	k.next = time.Now().Add(k.interval)
	k.timer.Reset(k.interval)
}

func (k *keepalive) guard(write func(string)) func(string) {
	if k == nil {
		return write
	}
	return func(delta string) {
		k.mu.Lock()
		defer k.mu.Unlock()
		write(delta)
		k.next = time.Now().Add(k.interval)
	}
}

func (k *keepalive) stop() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stopped = true
	k.timer.Stop()
}

func writeSSEPing(w http.ResponseWriter, flusher http.Flusher) {
	io.WriteString(w, ": ping\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
