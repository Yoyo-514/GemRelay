package gemini

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// wcModelHeaderBin 是 x-goog-ext-525001261-jspb 的 proto 版：JSPB 数组下标 n ↔ proto 字段 n+1。
// 字段 1=1、5=hex、15=mode、16=think。跟老协议一样，服务端选模型认这个头不认 payload。
func wcModelHeaderBin(hexID string, mode, think int) string {
	var b []byte
	b = append(b, 0x08, 0x01)
	if hexID != "" {
		b = append(b, 0x2a)
		b = binary.AppendUvarint(b, uint64(len(hexID)))
		b = append(b, hexID...)
	}
	if mode > 0 {
		b = append(b, 0x78) // 15<<3|0
		b = binary.AppendUvarint(b, uint64(mode))
	}
	if think > 0 {
		b = append(b, 0x80, 0x01) // 16<<3|0
		b = binary.AppendUvarint(b, uint64(think))
	}
	return base64.StdEncoding.EncodeToString(b)
}

type wcItem struct {
	ID      int64
	Payload json.RawMessage
}

// wcReadFrames 从 r 里逐帧读出 [id,payload] 项交给 fn，fn 返回 false 就停。
//
// 帧格式为「UTF-16 码元数\nJSON」，与 UTF-8 字节数不同。
func wcReadFrames(r io.Reader, fn func(wcItem) bool) error {
	br := bufio.NewReader(r)
	for {
		prefix, err := br.ReadSlice('\n')
		if errors.Is(err, io.EOF) {
			if len(strings.TrimSpace(string(prefix))) != 0 {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if err != nil {
			return err
		}
		line := strings.TrimSpace(string(prefix))
		if line == "" {
			continue
		}
		const maxFrameBytes = 8 * 1024 * 1024
		length, err := strconv.Atoi(line)
		if err != nil || length <= 0 || length > maxFrameBytes {
			return fmt.Errorf("invalid processSession frame length")
		}
		var data strings.Builder
		for units := 0; units < length; {
			c, size, err := br.ReadRune()
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			if err != nil {
				return err
			}
			if c == utf8.RuneError && size == 1 {
				return fmt.Errorf("invalid UTF-8 in processSession frame")
			}
			if data.Len()+size > maxFrameBytes {
				return fmt.Errorf("processSession frame exceeds byte limit")
			}
			units++
			if c > 0xffff {
				units++
			}
			if units > length {
				return fmt.Errorf("processSession frame splits a UTF-16 surrogate pair")
			}
			data.WriteRune(c)
		}
		var frame []json.RawMessage
		if err := json.Unmarshal([]byte(data.String()), &frame); err != nil {
			return fmt.Errorf("invalid processSession frame: %w", err)
		}
		for _, it := range frame {
			var pair []json.RawMessage
			if json.Unmarshal(it, &pair) != nil || len(pair) < 2 {
				continue
			}
			id, err := strconv.ParseInt(string(pair[0]), 10, 64)
			if err != nil {
				return fmt.Errorf("invalid processSession message ID")
			}
			if !fn(wcItem{ID: id, Payload: pair[1]}) {
				return nil
			}
		}
	}
}

// wcEvent 是一项下行 payload 的含义。
type wcEvent struct {
	Line string // 包成老格式的 wrb.fr 行（有内容才有）
	Ack  bool   // 服务端对 ofs=0 的确认（消息 [[]]）
	Done bool   // 生成完毕标记
	End  bool   // 流结束（[[null,null,null,[]]] 或 ["close"]）
	Err  *wcStatusError
}

// wcClassify 解析一项下行 payload。
//
// payload 是控制帧（["noop"] / ["close"]）、错误（{"__sm__":…}），或者一个只装一条消息的
// 数组 [msg]。内容消息形状：[null,[seq,null×5,[[flag,[rid],null,[null,null,null,X]]]]]，
// X 就是老响应的 inner 数组；flag=1 表示生成完毕。结束消息是 [null,null,null,[]]。
func wcClassify(p json.RawMessage) wcEvent {
	s := strings.TrimSpace(string(p))
	switch s {
	case `["noop"]`:
		return wcEvent{}
	case `["close"]`:
		return wcEvent{End: true}
	}
	if strings.HasPrefix(s, "{") {
		if e := wcParseStatus(p); e != nil {
			return wcEvent{Err: e}
		}
		return wcEvent{}
	}
	var msgs []json.RawMessage
	if json.Unmarshal(p, &msgs) != nil || len(msgs) == 0 {
		return wcEvent{}
	}
	msg := strings.TrimSpace(string(msgs[0]))
	switch msg {
	case `[null,null,null,[]]`:
		return wcEvent{End: true}
	case `[[]]`:
		return wcEvent{Ack: true}
	}
	var top []json.RawMessage
	if json.Unmarshal([]byte(msg), &top) != nil || len(top) < 2 {
		return wcEvent{}
	}
	var body []json.RawMessage
	if json.Unmarshal(top[1], &body) != nil || len(body) < 7 {
		return wcEvent{}
	}
	var cands [][]json.RawMessage
	if json.Unmarshal(body[6], &cands) != nil || len(cands) == 0 || len(cands[0]) < 4 {
		return wcEvent{}
	}
	ev := wcEvent{Done: strings.TrimSpace(string(cands[0][0])) == "1"}
	var wrap []json.RawMessage
	if json.Unmarshal(cands[0][3], &wrap) != nil || len(wrap) < 4 {
		return ev
	}
	inner := strings.TrimSpace(string(wrap[3]))
	if inner == "" || inner == "null" {
		return ev
	}
	line, _ := json.Marshal([]interface{}{[]interface{}{"wrb.fr", nil, inner}})
	ev.Line = string(line)
	return ev
}

// wcParseStatus 解析 {"__sm__":{"status":…}}。实测两种形状：
//
//	[[[16,"Request is missing required authentication credential…"]]]
//	[[{"error":{"code":400,"message":"Invalid JSON payload…"}}]]
func wcParseStatus(p json.RawMessage) *wcStatusError {
	var sm struct {
		SM struct {
			Status [][]json.RawMessage `json:"status"`
		} `json:"__sm__"`
	}
	if json.Unmarshal(p, &sm) != nil || len(sm.SM.Status) == 0 || len(sm.SM.Status[0]) == 0 {
		return nil
	}
	first := sm.SM.Status[0][0]
	var tuple []json.RawMessage
	if json.Unmarshal(first, &tuple) == nil && len(tuple) >= 1 {
		e := &wcStatusError{}
		_ = json.Unmarshal(tuple[0], &e.Code)
		if len(tuple) >= 2 {
			_ = json.Unmarshal(tuple[1], &e.Msg)
		}
		return e
	}
	var obj struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(first, &obj) == nil && obj.Error.Code != 0 {
		return &wcStatusError{Code: obj.Error.Code, Msg: obj.Error.Message}
	}
	return &wcStatusError{Code: 2, Msg: Truncate(string(p), 200)}
}
