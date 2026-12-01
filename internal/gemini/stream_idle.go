package gemini

import (
	"errors"
	"io"
	"sync"
	"time"
)

var ErrStreamIdleTimeout = errors.New("upstream stream idle timeout")

func readGenerationBody(body io.ReadCloser, onLine func(string) error, start time.Time, idle time.Duration) ([]byte, int64, error) {
	if idle <= 0 {
		defer body.Close()
		return readBody(body, onLine, start)
	}
	closeBody := sync.OnceFunc(func() { _ = body.Close() })
	defer closeBody()
	return readBody(&idleReader{body: body, idle: idle, closeBody: closeBody, expired: make(chan struct{})}, onLine, start)
}

// 只计算等待上游字节的时间；解析和向下游写入造成的耗时不计入。
type idleReader struct {
	body      io.Reader
	idle      time.Duration
	closeBody func()
	expired   chan struct{}
	timer     *time.Timer
}

func (r *idleReader) Read(p []byte) (int, error) {
	if r.timer == nil {
		r.timer = time.AfterFunc(r.idle, func() {
			r.closeBody()
			close(r.expired)
		})
	} else {
		r.timer.Reset(r.idle)
	}
	n, err := r.body.Read(p)
	if !r.timer.Stop() {
		<-r.expired
		return n, ErrStreamIdleTimeout
	}
	return n, err
}
