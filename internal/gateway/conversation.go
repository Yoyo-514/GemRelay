package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/google/uuid"

	"gemrelay/internal/config"
	"gemrelay/internal/cookies"
	"gemrelay/internal/gemini"
	"gemrelay/internal/pool"
	"gemrelay/internal/transport"
)

// convState 是一路 Gemini 原生会话的状态。整条会话绑定同一个 cookie / 出口，中途不换
// —— 换了 Gemini 就当成另一个会话，续接的 cid 失效。
type convState struct {
	cid, rid, rcid, tok26 string
	turn                  int    // 会话内轮次索引，填 inner[17]，逐轮 +1
	cookie                string // 会话绑定 cookie：登录号的 cookie，或匿名 /app 拿的 session
	sapisid               string // 登录态算 SAPISIDHASH 用；匿名为空
	isLogin               bool
	accountID             int64
	authUser              int
	proxyID               int64
	proxyURL              string
	updated               time.Time
}

const (
	// convTTL 跟导出 cookie ~2 小时寿命对齐，过期的会话状态没有复用价值。
	convTTL = 90 * time.Minute
	convMax = 4000
)

var (
	convMu    sync.Mutex
	convStore = map[convKey]convState{}
)

// convTake 原子取走最近的已知前缀。分叉或重复请求不能同时推进同一个上游会话。
func convTake(keys []convKey) (*convState, int) {
	convMu.Lock()
	defer convMu.Unlock()
	for i := len(keys) - 2; i >= 0; i-- {
		state, ok := convStore[keys[i]]
		if !ok {
			continue
		}
		delete(convStore, keys[i])
		if time.Since(state.updated) <= convTTL {
			return &state, i + 1
		}
	}
	return nil, 0
}

// convPut 存一路会话，超量就按最旧的淘汰一批。
func convPut(key convKey, snapshot convState) {
	convMu.Lock()
	defer convMu.Unlock()
	snapshot.updated = time.Now()
	convStore[key] = snapshot
	if len(convStore) > convMax {
		// 简单淘汰：删掉过期的；还超就删最旧的一小批。
		var oldestK convKey
		var oldestT time.Time
		first := true
		for k, v := range convStore {
			if time.Since(v.updated) > convTTL {
				delete(convStore, k)
				continue
			}
			if first || v.updated.Before(oldestT) {
				oldestK, oldestT, first = k, v.updated, false
			}
		}
		if len(convStore) > convMax {
			delete(convStore, oldestK)
		}
	}
}

var rcidRe = regexp.MustCompile(`"(rc_[A-Za-z0-9_-]{6,})"`)

// parseConvIDs 从 StreamGenerate 响应里取续接要用的四样：cid=[1][0]、rid=[1][1]、
// tok26=帧[26]、rcid=正文里的 rc_xxx（登录态续接第 3 位要用它，匿名为空）。
func parseConvIDs(raw string) (cid, rid, rcid, tok26 string) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[[") {
			continue
		}
		var arr []interface{}
		if json.Unmarshal([]byte(line), &arr) != nil {
			continue
		}
		for _, it := range arr {
			row, ok := it.([]interface{})
			if !ok || len(row) < 3 || row[0] != "wrb.fr" {
				continue
			}
			payload, ok := row[2].(string)
			if !ok {
				continue
			}
			var f []interface{}
			if json.Unmarshal([]byte(payload), &f) != nil {
				continue
			}
			if len(f) > 1 {
				if meta, ok := f[1].([]interface{}); ok && len(meta) >= 2 {
					if s, ok := meta[0].(string); ok && s != "" {
						cid = s
					}
					if s, ok := meta[1].(string); ok && s != "" {
						rid = s
					}
				}
			}
			if len(f) > 26 {
				if s, ok := f[26].(string); ok && s != "" {
					tok26 = s
				}
			}
		}
	}
	if m := rcidRe.FindStringSubmatch(raw); m != nil {
		rcid = m[1]
	}
	return
}

// getAnonSession 匿名 GET /app 拿一份 session cookie（NID/COMPASS 等），给匿名多轮当会话
// 载体。续接请求必须每轮带上它，否则被服务端当新会话（实测不带 0/4 通、带 4/4 通）。
// 必须走跟正式请求同一出口。
func getAnonSession(proxyURL string) (string, error) {
	req := func() (*http.Response, io.ReadCloser, []string, error) {
		if proxyURL != "" {
			r, err := http.NewRequest("GET", "https://gemini.google.com/app", nil)
			if err != nil {
				return nil, nil, nil, err
			}
			transport.ApplyBrowserRequestHeaders(r.URL, r.Header)
			resp, err := transport.ProxyClient(proxyURL).Do(r)
			if err != nil {
				return nil, nil, nil, err
			}
			return resp, resp.Body, resp.Header.Values("Set-Cookie"), nil
		}
		r, err := fhttp.NewRequest("GET", "https://gemini.google.com/app", nil)
		if err != nil {
			return nil, nil, nil, err
		}
		transport.ApplyBrowserRequestHeaders(r.URL, r.Header)
		resp, err := transport.TLSClient().Do(r)
		if err != nil {
			return nil, nil, nil, err
		}
		return nil, resp.Body, resp.Header.Values("Set-Cookie"), nil
	}
	_, body, setCookies, err := req()
	if err != nil {
		return "", err
	}
	if body != nil {
		io.Copy(io.Discard, body)
		body.Close()
	}
	var pairs []string
	seen := map[string]bool{}
	for _, sc := range setCookies {
		nv := strings.SplitN(sc, ";", 2)[0]
		name := strings.TrimSpace(strings.SplitN(nv, "=", 2)[0])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		pairs = append(pairs, strings.TrimSpace(nv))
	}
	if len(pairs) == 0 {
		return "", fmt.Errorf("匿名 /app 没返回 Set-Cookie")
	}
	return strings.Join(pairs, "; "), nil
}

// streamGenerateConv 发一路会话的一轮。turn==0 是首轮（建会话），>0 是续接（只发新消息）。
// 整条会话绑定 conv.cookie / conv.proxyID，中途不换号不换出口。成功后回填 conv 的
// cid/rid/rcid/tok26 和 turn+1，供下一轮续接。
func streamGenerateConv(ctx context.Context, prompt string, mc gemini.ModelConfig, conv *convState, account *pool.CookieAccount,
	onDelta, onReasoning func(string)) (*gemini.StreamResult, error) {
	previousProxyID := conv.proxyID
	p, slotOK, slotErr := pool.AcquireSlot(conv.proxyID)
	if !slotOK {
		return &gemini.StreamResult{AccountID: conv.accountID, AuthUser: conv.authUser, ProxyID: p.ID, ProxyName: p.Name}, slotErr
	}
	defer pool.ReleaseSlot(p.ID)
	proxyURL := p.URL
	pickedOK := p.ID > 0

	// 首轮定出口；续接沿用会话原出口（acquireSlot 已优先，但拿不到原出口时只能换，
	// 换了续接大概率失败，靠调用方回退到全量重发兜底）。
	if conv.turn == 0 {
		conv.proxyID = p.ID
		conv.proxyURL = proxyURL
		// 匿名首轮：没有登录 cookie，就地拿一份 session cookie 当会话载体。
		if conv.cookie == "" && !conv.isLogin {
			c, err := getAnonSession(proxyURL)
			if err != nil {
				return &gemini.StreamResult{ProxyID: p.ID, ProxyName: p.Name}, fmt.Errorf("建匿名会话失败: %w", err)
			}
			conv.cookie = c
		}
	}

	// 登录态每轮要带 at（XSRF）；匿名不要。
	xsrf := ""
	if account != nil {
		fresh, token, err := accountXSRF(*account, p)
		if err != nil {
			if gemini.IsLoginError(err) {
				pool.MarkCookieByStatus(conv.accountID, 401, err.Error())
			}
			return &gemini.StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID, AuthUser: conv.authUser},
				fmt.Errorf("取 XSRF 失败: %w", err)
		}
		conv.cookie, conv.sapisid = fresh.Cookie, cookies.SAPISID(fresh.Cookie)
		xsrf = token
	}

	inner := gemini.NewModelPayloadForSession(mc, conv.isLogin)
	gemini.ApplyPaidAccountSlot(ctx, inner, mc, conv.cookie, xsrf, proxyURL, conv.authUser)
	inner[0] = []interface{}{prompt, 0, nil, nil, nil, nil, 0}
	inner[1] = []interface{}{"en"}
	if conv.turn == 0 {
		inner[2] = []interface{}{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	} else {
		// 续接：[cid, rid, rcid(登录)/""(匿名), null×6, tok26]
		inner[2] = []interface{}{conv.cid, conv.rid, conv.rcid,
			nil, nil, nil, nil, nil, nil, conv.tok26}
	}
	inner[7] = 1
	inner[10] = 1
	inner[11] = 0
	inner[17] = []interface{}{[]interface{}{conv.turn}}
	inner[18] = 0
	inner[27] = 1
	inner[41] = []interface{}{1}
	inner[53] = 0
	reqUUID := uuid.NewString()
	inner[59] = reqUUID
	inner[61] = []interface{}{}

	innerJSON, _ := json.Marshal(inner)
	outerJSON, _ := json.Marshal([]interface{}{nil, string(innerJSON)})

	buildBody := func(at string) string {
		form := url.Values{}
		form.Set("f.req", string(outerJSON))
		if at != "" {
			form.Set("at", at)
		}
		return form.Encode()
	}
	body := buildBody(xsrf)

	geminiHeaders := gemini.BuildGeminiHeaders(conv.cookie, conv.sapisid, mc.HexID)
	gemini.SetAuthUserHeaders(geminiHeaders, conv.authUser)
	geminiHeaders["x-goog-ext-525001261-jspb"] = gemini.BuildModelHeader(mc.HexID, mc.WireMode(conv.isLogin), gemini.ModelThinkingValue(mc), uuid.NewString())
	geminiHeaders["x-goog-ext-525005358-jspb"] = fmt.Sprintf(`["%s",1]`, reqUUID)

	reqid := time.Now().UnixNano() % 1000000
	endpoint := fmt.Sprintf(
		"%s/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?bl=%s&hl=en&_reqid=%d&rt=c",
		gemini.AccountBase(conv.authUser), gemini.CurrentBL(proxyURL), reqid)

	stream := generationStream{mc: mc, strict: config.Runtime().StrictModel, onDelta: onDelta, onReasoning: onReasoning}
	tracker, rtracker := &stream.text, &stream.reasoning
	lineCB := stream.line

	t0 := time.Now()
	var lastErr error
	for attempt := 0; attempt < config.Runtime().RetryAttempts; attempt++ {
		statusCode, raw, ttfb, setCookie, err := gemini.DoGeminiRequestContext(ctx, endpoint, body, geminiHeaders, proxyURL, lineCB)
		if cancelErr := ctx.Err(); cancelErr != nil {
			return &gemini.StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID, AuthUser: conv.authUser}, cancelErr
		}
		if len(setCookie) > 0 && conv.cookie != "" {
			if merged := cookies.MergeSetCookie(conv.cookie, setCookie); merged != conv.cookie {
				conv.cookie = merged
			}
		}
		var mismatch *ModelDowngradeError
		if errors.As(err, &mismatch) {
			return &gemini.StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID, AuthUser: conv.authUser,
				Raw: string(raw), UpstreamModel: mismatch.Actual, Emitted: tracker.Text(), EmittedReasoning: rtracker.Text(),
				TTFBMs: ttfb, TotalMs: time.Since(t0).Milliseconds()}, err
		}
		if err != nil || statusCode != 200 || !gemini.HasContentFrame(string(raw)) {
			if err == nil && statusCode == 200 {
				lastErr = fmt.Errorf("续接无内容帧（会话可能已失效，raw %d 字节）", len(raw))
			} else if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("upstream HTTP %d: %s", statusCode, gemini.Truncate(string(raw), 160))
			}
			if pickedOK && !errors.Is(lastErr, errUpstreamFailureReply) && !errors.Is(lastErr, gemini.ErrStreamIdleTimeout) {
				pool.RecordProxyResult(p.ID, false, lastErr.Error())
			}
			if tracker.Text() != "" || rtracker.Text() != "" || !generationRetryAllowed(lastErr) {
				break
			}
			if attempt < config.Runtime().RetryAttempts-1 {
				time.Sleep(time.Duration(config.Runtime().RetryDelaySec) * time.Second)
			}
			continue
		}
		// 成功：回填续接状态。
		cid, rid, rcid, tok26 := parseConvIDs(string(raw))
		if cid != "" {
			conv.cid = cid
		}
		if rid != "" {
			conv.rid = rid
		}
		if rcid != "" {
			conv.rcid = rcid
		}
		conv.tok26 = tok26 // 每轮更新（可能为空）
		conv.turn++
		if pickedOK {
			pool.RecordProxyResult(p.ID, true, "")
		}
		pool.BindAccountProxy(conv.accountID, previousProxyID, p.ID)
		pool.MarkCookieByStatus(conv.accountID, 200, "")
		result := &gemini.StreamResult{
			Emitted:          tracker.Text(),
			EmittedReasoning: rtracker.Text(),
			Raw:              string(raw),
			Reasoning:        gemini.ExtractReasoning(string(raw)),
			UpstreamModel:    gemini.ExtractUpstreamModel(string(raw)),
			ProxyID:          p.ID,
			ProxyName:        p.Name,
			AccountID:        conv.accountID,
			AuthUser:         conv.authUser,
			TTFBMs:           ttfb,
			TotalMs:          time.Since(t0).Milliseconds(),
		}
		fetchImplicitMedia(mc, result, conv.cookie, conv.sapisid, xsrf, proxyURL)
		return result, nil
	}
	return &gemini.StreamResult{ProxyID: p.ID, ProxyName: p.Name, AccountID: conv.accountID, AuthUser: conv.authUser}, lastErr
}

// CallGeminiConv 是多轮开启时的入口：按历史前缀识别续接。
//   - 命中已知会话 → 只发最后一条新消息（user 或 tool 结果），历史留服务端（绕开字节墙）。
//   - 没命中 → 新建会话，首轮发全量拼接的历史（含 tools 指令，把当前上下文交给服务端）。
//
// 支持 tools（续接里也解析 ```tool_call``` 围栏）；图片走原单轮路径（callGemini）。
func CallGeminiConv(messages []map[string]interface{}, mc gemini.ModelConfig,
	tools []map[string]interface{}, toolChoice interface{},
	onDelta, onReasoning func(string)) (string, []ToolCall, *gemini.StreamResult, error) {
	return CallGeminiConvScoped(messages, mc, tools, toolChoice, "", onDelta, onReasoning)
}

// CallGeminiConvScoped separates continuation state by caller context.
func CallGeminiConvScoped(messages []map[string]interface{}, mc gemini.ModelConfig,
	tools []map[string]interface{}, toolChoice interface{}, caller string,
	onDelta, onReasoning func(string)) (string, []ToolCall, *gemini.StreamResult, error) {
	return callGeminiConv(context.Background(), messages, mc, tools, toolChoice, caller, onDelta, onReasoning)
}

func callGeminiConv(ctx context.Context, messages []map[string]any, mc gemini.ModelConfig,
	tools []map[string]any, toolChoice any, caller string,
	onDelta, onReasoning func(string)) (string, []ToolCall, *gemini.StreamResult, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, nil, err
	}
	messages = normalizeConvMessages(messages)
	conv, prefix := convTake(convPrefixKeys(messages, mc, tools, toolChoice, caller))
	var account *pool.CookieAccount
	if conv != nil && conv.isLogin {
		account = pool.AccountByID(conv.accountID)
		if account == nil || account.Status != "enabled" || account.AuthUser != conv.authUser || cookies.CookieIdentity(account.Cookie) != cookies.CookieIdentity(conv.cookie) {
			conv = nil
		}
	}
	fresh := conv == nil

	var prompt string
	if fresh {
		// 首轮带上 tools 指令：模型要靠它知道怎么吐 tool_call 围栏，续接轮不再重发
		//（指令已在服务端首轮历史里）。
		prompt, _ = MessagesToPrompt(messages, tools, toolChoice)
	} else {
		prompt = buildPrompt(messages[prefix:], nil, nil)
	}
	if fresh {
		config.Logf("[conv] 新会话，首轮发 %d 字节（tools=%d）", len(prompt), len(tools))
	} else {
		config.Logf("[conv] 续接命中 turn=%d，只发 %d 字节（历史留服务端）", conv.turn, len(prompt))
	}

	attempts := &accountAttempts{tried: map[int64]bool{}}
	var res *gemini.StreamResult
	var err error
	for {
		if fresh {
			conv = &convState{}
			account = nil
			if !AnonymousEligible(mc, false) {
				a, pickErr := attempts.pick(mc)
				if pickErr != nil {
					finishModelError(mc, pickErr)
					return "", nil, res, pickErr
				}
				if a != nil {
					account = a
					attempts.tried[a.ID] = true
					conv.isLogin, conv.accountID, conv.authUser, conv.proxyID = true, a.ID, a.AuthUser, a.ProxyID
				}
			}
		}
		res, err = streamGenerateConv(ctx, prompt, mc, conv, account, onDelta, onReasoning)
		if cancelErr := ctx.Err(); cancelErr != nil {
			return "", nil, res, cancelErr
		}
		if err == nil {
			break
		}
		retry := attempts.retry(mc, res, err)
		if !fresh || !retry {
			break
		}
	}
	if err != nil {
		finishModelError(mc, err)
		return "", nil, res, err
	}
	text, toolCalls, err := parseGeneratedResult(gemini.ExtractResponseText(res.Raw), res, len(tools) > 0)
	if err != nil {
		return "", nil, res, err
	}
	// 只发布新轮次；工具调用也属于这条助手回复的续接身份。
	if conv.cid != "" && conv.rid != "" {
		full := appendConvMessage(messages, convReply(text, toolCalls))
		keys := convPrefixKeys(full, mc, tools, toolChoice, caller)
		convPut(keys[len(keys)-1], *conv)
	}
	return text, toolCalls, res, nil
}
