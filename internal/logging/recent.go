// Package logging 保存可在管理面板查看的内存诊断记录。
package logging

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	capacity        = 1000
	maxMessageBytes = 1024
)

type Entry struct {
	ID      int64     `json:"id"`
	TS      time.Time `json:"ts"`
	Time    string    `json:"time"`
	Level   string    `json:"level"`
	Source  string    `json:"source"`
	Message string    `json:"message"`
	Raw     string    `json:"raw"`
}

type Filter struct {
	Tail    int
	SinceID int64
	Source  string
	Level   string
	Query   string
}

var recent struct {
	sync.RWMutex
	entries [capacity]Entry
	nextID  int64
	count   int
}

var (
	tagPattern = regexp.MustCompile(`^\[([a-zA-Z0-9_-]+)\]\s*`)
	errorText  = regexp.MustCompile(`\b(?:fail(?:ed|ure)?|error|panic|http\s+(?:401|403|5\d\d))\b`)
	warnText   = regexp.MustCompile(`\b(?:warn(?:ing)?|retry|cooldown|http\s+429)\b`)
)

// Log 接收程序内定义的格式串。字符串和错误参数可能含上游正文、会话或凭据，
// 管理日志只保留模板与数值指标；终端日志仍由调用方按原配置输出。
func Log(now time.Time, format string, args ...any) {
	safe := make([]any, len(args))
	for i, arg := range args {
		switch arg.(type) {
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, time.Duration:
			safe[i] = arg
		default:
			safe[i] = redacted{}
		}
	}
	line := strings.TrimSpace(fmt.Sprintf(format, safe...))
	if len(line) > maxMessageBytes {
		n := maxMessageBytes - len("…")
		for !utf8.RuneStart(line[n]) {
			n--
		}
		line = line[:n] + "…"
	}
	source, message := "general", line
	if m := tagPattern.FindStringSubmatch(line); m != nil {
		source, message = strings.ToLower(m[1]), line[len(m[0]):]
	}
	entry := Entry{TS: now, Time: now.Format("15:04:05"), Level: levelOf(message), Source: source, Message: message}
	entry.Raw = "[" + entry.Time + "] " + line
	recent.Lock()
	entry.ID = recent.nextID + 1
	recent.entries[recent.nextID%capacity] = entry
	recent.nextID++
	recent.count = min(recent.count+1, capacity)
	recent.Unlock()
}

type redacted struct{}

func (redacted) Format(s fmt.State, _ rune) { fmt.Fprint(s, "[已省略]") }

func levelOf(message string) string {
	message = strings.ToLower(message)
	for _, marker := range []string{"失败", "被风控", "拒绝"} {
		if strings.Contains(message, marker) {
			return "ERROR"
		}
	}
	if errorText.MatchString(message) {
		return "ERROR"
	}
	for _, marker := range []string{"限流", "重试", "跳过"} {
		if strings.Contains(message, marker) {
			return "WARN"
		}
	}
	if warnText.MatchString(message) {
		return "WARN"
	}
	return "INFO"
}

// Recent 返回匹配条件的最后 Tail 条，按 ID 递增排列。
func Recent(f Filter) []Entry {
	if f.Tail <= 0 {
		f.Tail = 100
	}
	f.Tail = min(f.Tail, capacity)
	f.Source = strings.TrimSpace(f.Source)
	f.Level = strings.TrimSpace(f.Level)
	query := strings.ToLower(strings.TrimSpace(f.Query))
	recent.RLock()
	entries := make([]Entry, 0, min(f.Tail, recent.count))
	for offset := 1; offset <= recent.count && len(entries) < f.Tail; offset++ {
		e := recent.entries[(recent.nextID-int64(offset))%capacity]
		if e.ID <= f.SinceID {
			break
		}
		if f.Source != "" && !strings.EqualFold(e.Source, f.Source) || f.Level != "" && !strings.EqualFold(e.Level, f.Level) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(e.Raw), query) && !strings.Contains(e.Source, query) {
			continue
		}
		entries = append(entries, e)
	}
	recent.RUnlock()
	slices.Reverse(entries)
	return entries
}

// Clear 清空内存记录，递增 ID 保留，已有 since_id 可以继续使用。
func Clear() {
	recent.Lock()
	clear(recent.entries[:])
	recent.count = 0
	recent.Unlock()
}
