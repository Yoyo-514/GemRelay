package gemini

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"

	"gemrelay/internal/config"
	"gemrelay/internal/transport"
)

// Gemini 服务端认的模型 id，来自 batchexecute?rpcids=otAQ7b 返回的权威清单。
const (
	hexFlash36   = "fbb127bbb056c959" // 3.6 Flash
	hexFlashLite = "cf41b0e0dd7d53e5" // 3.5 Flash-Lite
	hexPro31     = "9d8ca3786ebdfbea" // 3.1 Pro
	// 3.7 Flash：按账号灰度放出。hex 是 otAQ7b 里 3.7 条目的**主 hex**（第一个元素），
	// 两个独立已灰度账号的清单里都是它、且有 3.7 号的用户实测发它回报 "3.7 Flash"
	// （issue #4 / PR #11）。注意别用 compat 列表里那个 797f3d0293f288ad —— 那是
	// "当前 Flash" 泛指针，老批次号发它拿到的是 3.6，会冒充 3.7。老批次号发这个主 hex
	// 会干净降级成 3.5 Flash-Lite（跟 3.1 Pro 一样），所以 gate 成要 cookie。
	hexFlash38 = "56fdd199312815e2" // 3.8 Flash（原记 3.7；Google 把这个 hex 原地升成 3.8，HAR 响应帧显示名已是 "3.8 Flash"）
	hexArgon4  = "95a4c0abcba24364" // 4 Carbon（原 4 Argon）
	hexNeon4   = "e6fa609c3fa255c0" // 4 Neon（接替 3.1 Pro 的 mode 3）
)

// innerSlots 是 payload 里 inner 数组的长度。浏览器发 97-98 槽，我们原来只开 80，
// 于是 inner[80]（扩展思考）连位置都没有、想填也填不进去。
//
// 加长本身是安全的：曾经把它从 80 加到 102 来试 inner[79] 会不会复活，结论是不会
// —— 模型选择完全由 x-goog-ext-525001261-jspb header 决定，长度不影响。
const InnerSlots = 99

// PersistentConversationTool 是付费文本路由的 inner[49] 值，会使临时对话失效。
const PersistentConversationTool = 40

// inner[80] / 模型 header 下标 15 的取值：1=普通，2=扩展思考。
//
// **只在登录态生效**：匿名请求带上它服务端静默忽略，回报的仍是普通模型、思考链 0
// 字符（对齐登录态抓包参数复测 3 组，8 次全灭）。所以带这个的模型跟 3.1 Pro 一样，
// 没 cookie 时不暴露。
const (
	thinkingNormal   = 1
	thinkingExtended = 2
	thinkingMedium   = 4 // 上游 Argon thinking-medium 的线值。
)

// ModelConfig holds the server-side model id plus the legacy MODE_CATEGORY value.
type ModelConfig struct {
	// HexID 走 x-goog-ext-525001261-jspb header，是服务端唯一认的模型开关。
	// 实测：不发这个 header 时 inner[79] 取 1..6 全部落到 3.5 Flash-Lite；
	// header 写 3.6 而 inner[79] 写 6 时拿到的是 3.6 —— header 压过 inner[79]。
	HexID           string
	Mode            int
	AnonMode        int      // 匿名与登录态使用不同的路由；0 表示共用 Mode。
	Upstream        string   // 严格校验使用的上游主显示名；空表示跳过。
	Retired         string   // 上游下线原因；空表示仍可使用。
	UpstreamAliases []string // 已确认改名后的其他显示名。
	Desc            string
	// Thinking 为真时填 inner[80]=2，即网页 UI 上的「扩展思考」。跟 HexID 正交
	// —— 三个模型都能开，不是某个专属模型。
	Thinking  bool
	thinkWire int // 上游明确指定的思考线值，优先于 Thinking。
	// Tool 非 0 时填 inner[49]，让服务端换后端模型生成媒体产物（14=生图 Nano Banana
	// / 21=音乐 Lyria）。产物不在 StreamGenerate 响应里，要再走 hNvQHb 拿下载链、
	// 用下载 host 认的 cookie 子集下回原始字节，见 media.go。跟登录态绑定：匿名请求
	// 这个会被静默降级成一句「Are you signed in?」文本。
	VideoAspect int // 视频方向：16=横屏，17=竖屏。
	Tool        int
}

// 只暴露服务端清单（batchexecute?rpcids=otAQ7b）里真实存在的模型。
// 旧的 gemini-3.5-flash / -thinking / -thinking-lite / gemini-auto /
// gemini-flash-lite 别名已移除：它们在服务端没有对应条目，留着只会让人
// 以为有五种不同的模型可选。
var Models = map[string]ModelConfig{
	"gemini-3.6-flash":               {HexID: hexFlash36, Mode: 1, AnonMode: 6, Upstream: "3.6 Flash", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "Default Flash route; anonymously uses the web app's Auto mode"},
	"gemini-3.5-flash-lite":          {HexID: hexFlashLite, Mode: 6, AnonMode: 1, Upstream: "3.5 Flash-Lite", Desc: "Lightweight anonymous model; signed-in free accounts may be routed to 4 Hydrogen"},
	"gemini-3.1-pro":                 {HexID: hexPro31, Mode: 3, Upstream: "3.1 Pro", UpstreamAliases: []string{"4 Neon"}, Desc: "Legacy name for the 4 Neon route; requires a paid account"},
	"gemini-3.8-flash":               {HexID: hexFlash38, Mode: 1, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "Legacy Flash route now used by 4 Hydrogen; requires a signed-in account"},
	"gemini-3.7-flash":               {HexID: hexFlash38, Mode: 1, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "Alias of gemini-3.8-flash"},
	"gemini-4-hydrogen":              {HexID: hexFlash38, Mode: 1, Upstream: "4 Hydrogen", Desc: "4 Hydrogen; available to free and paid signed-in accounts"},
	"gemini-4-neon":                  {HexID: hexNeon4, Mode: 3, Upstream: "4 Neon", UpstreamAliases: []string{"3.1 Pro"}, Desc: "4 Neon; deeper analysis for paid accounts"},
	"gemini-4-carbon":                {HexID: hexArgon4, Mode: 8, Upstream: "4 Carbon", UpstreamAliases: []string{"4 Argon"}, Desc: "4 Carbon (formerly 4 Argon); requires a paid account"},
	"gemini-4-argon":                 {HexID: hexArgon4, Mode: 8, Upstream: "4 Argon", UpstreamAliases: []string{"4 Carbon"}, Desc: "Legacy name for gemini-4-carbon"},
	"gemini-4-argon-thinking":        {HexID: hexArgon4, Mode: 8, Thinking: true, Upstream: "4 Argon", UpstreamAliases: []string{"4 Carbon"}, Desc: "4 Carbon/Argon extended thinking; currently answers at normal tier"},
	"gemini-4-argon-thinking-medium": {HexID: hexArgon4, Mode: 8, thinkWire: thinkingMedium, Upstream: "4 Argon", UpstreamAliases: []string{"4 Carbon"}, Desc: "4 Carbon/Argon medium thinking; requires a paid account"},

	// 扩展思考版。inner[80]=2 跟模型 hex 正交，都能开；但只在登录态生效，
	// 所以跟 3.1 Pro 一样在没 cookie 时不暴露。
	"gemini-3.6-flash-thinking":      {HexID: hexFlash36, Mode: 1, Thinking: true, Upstream: "3.6 Flash", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "3.6 Flash with extended thinking; needs a signed-in cookie"},
	"gemini-3.5-flash-lite-thinking": {HexID: hexFlashLite, Mode: 6, Thinking: true, Upstream: "3.5 Flash-Lite", Desc: "3.5 Flash-Lite with extended thinking; needs a signed-in cookie"},
	"gemini-3.1-pro-thinking":        {HexID: hexPro31, Mode: 3, Thinking: true, Upstream: "3.1 Pro", UpstreamAliases: []string{"4 Neon"}, Desc: "Legacy name for gemini-4-neon-thinking"},
	"gemini-4-hydrogen-thinking":     {HexID: hexFlash38, Mode: 1, Thinking: true, Upstream: "4 Hydrogen", Desc: "4 Hydrogen thinking; paid accounts can receive the high tier"},
	"gemini-4-neon-thinking":         {HexID: hexNeon4, Mode: 3, Thinking: true, Upstream: "4 Neon", UpstreamAliases: []string{"3.1 Pro"}, Desc: "4 Neon thinking route; currently answers at normal tier"},
	"gemini-3.8-flash-thinking":      {HexID: hexFlash38, Mode: 1, Thinking: true, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "3.8 Flash with extended thinking; needs a signed-in cookie"},
	"gemini-3.7-flash-thinking":      {HexID: hexFlash38, Mode: 1, Thinking: true, Upstream: "3.8 Flash", UpstreamAliases: []string{"4 Hydrogen"}, Desc: "alias of gemini-3.8-flash-thinking"},

	// 媒体生成。inner[49] 一填，服务端换后端模型出图/出乐；产物走 hNvQHb + 下载 host
	// 取回，以 base64 data URL 塞进 content 返回。都要登录态，没 cookie 时不暴露。
	"gemini-image": {HexID: hexFlash36, Mode: 1, Tool: ToolImage, Desc: "Image generation (Nano Banana); returns a base64 data URL; needs a signed-in cookie"},
	"gemini-music": {HexID: hexFlash36, Mode: 1, Tool: ToolMusic, Desc: "Music generation (Lyria, ~30s); returns a base64 data URL; needs a signed-in cookie"},
	"gemini-video": {HexID: hexFlash36, Mode: 1, Tool: ToolVideo, VideoAspect: 16, Desc: "Video generation (Veo, async); returns a base64 data URL; needs a signed-in cookie (usually a paid account)"},
	// 画布：生成 immersive 交互 HTML 文档，内联返回（不是二进制、不用下载）。要登录态。
	"gemini-canvas": {HexID: hexFlash36, Mode: 1, Tool: ToolCanvas, Desc: "Canvas: generates an interactive HTML document (returned inline as a ```html block); needs a signed-in cookie"},
}

// ModelNeedsLogin 判断一个模型是否必须登录态才真正生效。匿名请求这批会被服务端
// 静默降级：3.1 Pro / 3.8 Flash → 3.5 Flash-Lite；思考链消失；媒体工具变成一句
// "Are you signed in?" 文本。是「没 cookie 时排除哪些模型」和「#20 匿名优先要不要
// 占一个 cookie 账号」共用的单一判据。
//
// 按 HexID + Thinking + Tool 判：Pro / 新款 Flash / Argon 需要登录态，
// 其余登录模型由 Thinking 或 Tool 覆盖。
func ModelNeedsLogin(mc ModelConfig) bool {
	return mc.HexID == hexPro31 || mc.HexID == hexNeon4 || mc.HexID == hexFlash38 || mc.HexID == hexArgon4 || mc.Thinking || mc.thinkWire > 0 || mc.Tool > 0
}

// WireMode 返回请求头与请求体使用的同一个模式值。
func (mc ModelConfig) WireMode(signedIn bool) int {
	if !signedIn && mc.AnonMode != 0 {
		return mc.AnonMode
	}
	return mc.Mode
}

// ModelGroup 归并共用账号额度的路由，保留各旧模型名的请求 ID。
func (mc ModelConfig) ModelGroup() string {
	if mc.HexID == hexPro31 {
		return hexNeon4
	}
	return mc.HexID
}

// ModelThinkingValue 返回请求头和请求体共用的思考线值。
func ModelThinkingValue(mc ModelConfig) int {
	if mc.thinkWire > 0 {
		return mc.thinkWire
	}
	if mc.Thinking {
		return thinkingExtended
	}
	return thinkingNormal
}

// NewModelPayload 初始化登录态的模型参数。
func NewModelPayload(mc ModelConfig) []interface{} { return NewModelPayloadForSession(mc, true) }

// NewModelPayloadForSession 初始化单轮和多轮共用的模型参数。
func NewModelPayloadForSession(mc ModelConfig, signedIn bool) []interface{} {
	mode := mc.WireMode(signedIn)
	inner := make([]interface{}, InnerSlots)
	inner[6] = []interface{}{0}
	inner[30] = []interface{}{4}
	inner[68] = 1
	inner[79] = mode
	thinking := ModelThinkingValue(mc)
	inner[80] = thinking
	inner[91] = 0
	inner[96] = 0
	if thinking != thinkingNormal {
		inner[96] = 1
	}
	switch mode {
	case 8:
		inner[6] = []interface{}{1}
		inner[30] = []interface{}{}
		inner[49] = PersistentConversationTool
		inner[68] = 2
		inner[83] = 1
		inner[91] = 1
		inner[96] = 1
		inner[98] = 1
	case 3:
		if signedIn {
			inner[49] = PersistentConversationTool
		}
	}
	if mc.Tool != 0 {
		inner[49] = mc.Tool
	}
	return inner
}

// StreamResult holds raw body + per-request proxy + timing info.
type StreamResult struct {
	// Emitted 是流式模式下已经通过 onDelta 发出去的文本；非流式为空。
	Emitted string
	Raw     string
	// Reasoning 是模型的思考链（只有 3.1 Pro 会产出）。
	// 上游每次都发，我们以前只取正文、把它扔了。
	Reasoning string
	// EmittedReasoning 是流式下已经通过 onReasoning 发出去的思考链；非流式为空。
	EmittedReasoning string
	// UpstreamModel 是服务端在响应帧 [42] 里自报的模型显示名。
	// 跟请求的模型未必一致：gemini-3.1-pro 匿名时被静默降级成 3.5 Flash-Lite，
	// 只看请求名根本发现不了，所以这个字段要一直记着。
	UpstreamModel string
	ProxyID       int64
	ProxyName     string
	// 用了 cookie 池里的哪个账号，0 = 匿名。失败的请求也要带上——
	// 排查"加了 cookie 就大面积失败"时，最需要知道的正是失败那条用的哪个号。
	AccountID    int64
	AccountLabel string
	AuthUser     int
	TTFBMs       int64
	TotalMs      int64
	// Artifacts 是媒体模型（生图/音乐）取回的产物原始字节，非媒体模型为空。
	Artifacts []MediaArtifact
	// MediaErr 记媒体产物取回失败的原因：生成本身 200 了、但走 hNvQHb / 下载那步挂了。
	// 调用方据此报错，而不是返回一个只有文字没有图的「半成功」。
	ConversationID, ResponseID, CandidateID string
	MediaErr                                string
}

// 一个请求最多试几个 cookie。池子大时挨个试到底会让失败请求拖很久，
// 而连试 3 个都不行基本说明是池子整体的问题，不是撞上个别坏号。
const MaxCookieTries = 3

// deltaTracker 把上游的累积帧转成增量。
//
// 上游每帧带的是**到目前为止的全文**，不是新增部分，所以要跟已发出的做前缀
// 比对。帧之间偶尔不满足前缀关系（模型改写、或 clean 掉的 artifact 落在边界
// 上），这时宁可跳过也不能发——发了就等于把重复内容推给客户端，而已发出的
// 内容收不回来。漏掉的部分由调用方在结束时用 remainingText 补齐。
type DeltaTracker struct{ emitted string }

// Push 吃进一帧的累积全文，返回相对上一次的增量；没有新增或无法安全 diff 时返回 ""。
func (d *DeltaTracker) Push(fullText string) string {
	safe := cleanGeminiText(fullText)
	for _, trailingLink := range unstableLinkSuffixes {
		if loc := trailingLink.FindStringIndex(safe); loc != nil {
			safe = safe[:loc[0]]
			break
		}
	}
	if len(safe) <= len(d.emitted) || !strings.HasPrefix(safe, d.emitted) {
		return ""
	}
	delta := safe[len(d.emitted):]
	d.emitted = safe
	return delta
}

// 上游可能把帧尾的半截 URL 改写成自动链接；等后续正文或最终响应确定边界。
var unstableLinkSuffixes = [...]*regexp.Regexp{
	regexp.MustCompile(`\[https?://[^\s\]]+\]\(https?://[^\s)]+\)$`),
	regexp.MustCompile(`\[https?://[^\s\]]*(?:\](?:\([^)]*)?)?$`),
	regexp.MustCompile(`<?\bhttps?://[^\s)\]>` + "`" + `"'<]*$`),
	regexp.MustCompile(`(?:[\[<]?(?:\bhttps?(?::/?)?|\bhtt|\bht|\bh)|[\[<])$`),
}

// fileRef 是一个已上传附件的引用。
type FileRef struct {
	Ref  string // 上传返回的路径，形如 /contrib_service/ttl_1d/…
	Name string // 展示给模型看的文件名
	Kind int    // 附件类型：1=图片，2=视频，3=普通文件，4=音频
	Mime string // 内容类型，服务端按它决定怎么解析附件
}

// upstreamModelRe 匹配响应帧里服务端自报的模型显示名（帧的 [42] 位）。
// 形如 ...,"fbb127bbb056c959",null,null,"3.6 Flash",true,...
var upstreamModelRe = regexp.MustCompile(`\\"[0-9a-f]{16}\\",null,null,\\"([^"\\]{1,40})\\"`)

// ExtractUpstreamModel 取服务端实际使用的模型名，取不到返回空串。
func ExtractUpstreamModel(raw string) string {
	models := ExtractUpstreamModels(raw)
	if len(models) == 0 {
		return ""
	}
	return models[len(models)-1]
}

// ExtractUpstreamModels 按协议顺序提取全部模型证据。
func ExtractUpstreamModels(raw string) []string {
	matches := upstreamModelRe.FindAllStringSubmatch(raw, -1)
	models := make([]string, 0, len(matches))
	for _, match := range matches {
		models = append(models, match[1])
	}
	return models
}

// BuildModelHeader 拼 x-goog-ext-525001261-jspb，形状逐槽取自抓包：
//
//	[1,null,null,null,"<hex>",null,null,0,[4,5,6,8],null,null,1,null,null,<mode>,<think>,"<uuid>"]
//	下标                4                8                          14      15       16
//
// 下标 14 跟 inner[79] 同值、下标 15 跟 inner[80] 同值 —— 模型和思考模式在 header 和
// payload 里各存一份。**服务端认的是 header**：只填 inner[80]=2 而 header 留最小形式，
// 三个模型实测思考链全是 0 字符；这跟模型选择本身"header 压过 inner[79]"是同一个规律。
//
// 下标 16 是**另一个** uuid，跟 inner[59] 不是一个值 —— 跟 inner[59] 同值的是
// x-goog-ext-525005358-jspb。两份抓包都是这个规律，别图省事复用同一个。
//
// uuid 留空时退回最小形式（匿名路径不需要这些槽位，少发一截更省事）。
func BuildModelHeader(hexID string, mode, think int, uuid string) string {
	if uuid == "" {
		return fmt.Sprintf(`[1,null,null,null,"%s"]`, hexID)
	}
	return fmt.Sprintf(
		`[1,null,null,null,"%s",null,null,0,[4,5,6,8],null,null,1,null,null,%d,%d,"%s"]`,
		hexID, mode, think, uuid)
}

// BuildGeminiHeaders 准备 StreamGenerate 必需的应用层 header。
// hexID 决定服务端用哪个模型；留空则服务端一律回落到 3.5 Flash-Lite。
func BuildGeminiHeaders(cookieStr, sapisid, hexID string) map[string]string {
	h := map[string]string{
		"Accept":          "*/*",
		"Accept-Language": "en-US,en;q=0.9",
		"Content-Type":    "application/x-www-form-urlencoded;charset=UTF-8",
		"Origin":          "https://gemini.google.com",
		"Referer":         "https://gemini.google.com/app",
		"X-Same-Domain":   "1",
		"X-Goog-AuthUser": "0",
		// 这两个浏览器每次都发，值是固定的。
		"x-goog-ext-73010989-jspb": "[0]",
		"x-goog-ext-73010990-jspb": "[0,0,0]",
	}
	if hexID != "" {
		h["x-goog-ext-525001261-jspb"] = BuildModelHeader(hexID, 0, 0, "")
	}
	if cookieStr != "" {
		h["Cookie"] = cookieStr
	}
	if sapisid != "" {
		h["Authorization"] = makeSAPISIDHash(sapisid)
	}
	return h
}

// DoGeminiRequest 发一次请求到 endpoint。proxyURL 非空走 stdlib（支持 socks5/http），
// 空走 tls-client（chrome146 真指纹）。返回 (HTTP status, body bytes, err)。
// 返回值多了 setCookie：服务端几乎每个响应都在刷新 SIDCC / __Secure-1PSIDCC /
// __Secure-3PSIDCC，浏览器收下再带回去。一直发旧值的客户端会被判定为过期会话，
// 实测号活一两小时就失效 —— 所以这些必须收下来并写回账号。
func DoGeminiRequest(endpoint, body string, headers map[string]string, proxyURL string,
	onLine func(string) error) (int, []byte, int64, []string, error) {
	return DoGeminiRequestContext(context.Background(), endpoint, body, headers, proxyURL, onLine)
}

func DoGeminiRequestContext(ctx context.Context, endpoint, body string, headers map[string]string, proxyURL string,
	onLine func(string) error) (int, []byte, int64, []string, error) {
	sendAt := time.Now()
	idle := time.Duration(config.Runtime().StreamIdleTimeoutSec) * time.Second
	if proxyURL != "" {
		// 走 stdlib 的 http.ProxyURL，已知能过 socks5/socks5h。
		req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(body))
		if err != nil {
			return 0, nil, 0, nil, err
		}
		transport.ApplyBrowserRequestHeaders(req.URL, req.Header)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		client := transport.ProxyClient(proxyURL)
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, 0, nil, err
		}
		raw, ttfb, err := readGenerationBody(resp.Body, onLine, sendAt, idle)
		return resp.StatusCode, raw, ttfb, resp.Header.Values("Set-Cookie"), err
	}

	// 直连 → tls-client，保留 chrome146 TLS/HTTP2 真指纹
	req, err := fhttp.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(body))
	if err != nil {
		return 0, nil, 0, nil, err
	}
	transport.ApplyBrowserRequestHeaders(req.URL, req.Header)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := transport.TLSClient()
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, 0, nil, err
	}
	raw, ttfb, err := readGenerationBody(resp.Body, onLine, sendAt, idle)
	return resp.StatusCode, raw, ttfb, resp.Header.Values("Set-Cookie"), err
}

// readBody 读完整个响应体并原样返回；onLine 非 nil 时每读到一行就回调一次，
// 让上层能在上游还没写完时就往客户端转发。
//
// 始终走逐行扫描（而不是 onLine==nil 时图省事用 io.ReadAll），因为要拿到
// **第一行到达的时刻**当 TTFB。用 ReadAll 的话读完才返回，测出来的"首字节
// 耗时"实际是完整耗时，跟总耗时永远一样。
//
// start 必须是**请求发出前**的时刻，由调用方传入。放在本函数里取 time.Now()
// 是不对的：那时 client.Do 已经返回、响应头甚至部分 body 都到了，测出来恒为 0。
func readBody(r io.Reader, onLine func(string) error, start time.Time) ([]byte, int64, error) {
	var buf bytes.Buffer
	sc := bufio.NewScanner(io.TeeReader(r, &buf))
	// 单帧可能很大（实测见过 40 万字节的响应），默认 64KB 上限不够。
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var ttfb int64 = -1
	for sc.Scan() {
		if ttfb < 0 {
			ttfb = time.Since(start).Milliseconds()
		}
		if onLine != nil {
			if err := onLine(sc.Text()); err != nil {
				return buf.Bytes(), ttfb, err
			}
		}
	}
	if ttfb < 0 {
		ttfb = time.Since(start).Milliseconds()
	}
	if err := sc.Err(); err != nil {
		return buf.Bytes(), ttfb, err
	}
	return buf.Bytes(), ttfb, nil
}

// ReasoningInLine 从单个 wrb.fr 行里取出思考链。
//
// 位置是 inner[4][0][37][0][0]，比正文（inner[4][0][1][0]）深两层。
// 只有 3.1 Pro 会产出，3.6 Flash / Flash-Lite 恒为空。
//
// 时序（实测一次过河谜题）：思考链在头 5 帧里累积到 660 字符，此时正文还是空；
// 从第 6 帧起正文开始增长而思考链冻结不再变。两者都是**累积全文**不是增量，
// 所以流式侧可以直接复用 deltaTracker 的前缀 diff。
func ReasoningInLine(line string) string { return ParseStreamFrame(line).Reasoning() }

// StreamFrame 保存已解码的 wrb.fr 负载，正文、思考和失败标志共用一次解码。
// 无内容的控制帧用零值表示。
type StreamFrame struct{ inner []any }

func ParseStreamFrame(line string) StreamFrame {
	if !strings.Contains(line, `"wrb.fr"`) {
		return StreamFrame{}
	}
	var rows [][]json.RawMessage
	if json.Unmarshal([]byte(line), &rows) != nil || len(rows) == 0 || len(rows[0]) < 3 || string(rows[0][0]) != `"wrb.fr"` {
		return StreamFrame{}
	}
	var payload string
	if json.Unmarshal(rows[0][2], &payload) != nil || payload == "" {
		return StreamFrame{}
	}
	var inner []any
	if json.Unmarshal([]byte(payload), &inner) != nil {
		return StreamFrame{}
	}
	return StreamFrame{inner: inner}
}

func (f StreamFrame) IsFailureReply() bool {
	if len(f.inner) <= 31 {
		return false
	}
	switch flag := f.inner[31].(type) {
	case bool:
		return flag
	case float64:
		return flag != 0
	}
	return false
}

func (f StreamFrame) Reasoning() string {
	if len(f.inner) <= 4 {
		return ""
	}
	parts, ok := f.inner[4].([]any)
	if !ok || len(parts) == 0 {
		return ""
	}
	p0, ok := parts[0].([]interface{})
	if !ok || len(p0) <= 37 {
		return ""
	}
	lvl1, ok := p0[37].([]interface{})
	if !ok || len(lvl1) == 0 {
		return ""
	}
	lvl2, ok := lvl1[0].([]interface{})
	if !ok || len(lvl2) == 0 {
		return ""
	}
	s, _ := lvl2[0].(string)
	return s
}

// ExtractReasoning 取整个响应里最长的那段思考链。
// 取最长而不是最后一个：思考链冻结后，后续帧该位置可能缺失或被截短。
//
// 必须跟 extractResponseText 一样过 cleanGeminiText：流式侧 deltaTracker 推的是
// 清洗过的文本，这里不清洗的话两者前缀对不上，收尾补发时会把整段思考链重发一遍
// （实测块顺序变成 R→C→R）。
func ExtractReasoning(raw string) string {
	best := ""
	for _, line := range strings.Split(raw, "\n") {
		if r := ReasoningInLine(line); len(r) > len(best) {
			best = r
		}
	}
	return cleanGeminiText(best)
}

// TextsInLine 从单个 wrb.fr 行里取出候选回复文本。
// 上游每帧带的是**累积全文**而不是增量，所以流式转发时要自己做前缀 diff。
func TextsInLine(line string) []string { return ParseStreamFrame(line).Texts() }

func (f StreamFrame) Texts() []string {
	if len(f.inner) <= 4 {
		return nil
	}
	parts, ok := f.inner[4].([]any)
	if !ok {
		return nil
	}
	var texts []string
	for _, p := range parts {
		pl, ok := p.([]interface{})
		if !ok || len(pl) < 2 {
			continue
		}
		tl, ok := pl[1].([]interface{})
		if !ok {
			continue
		}
		for _, t := range tl {
			if s, ok := t.(string); ok && s != "" {
				texts = append(texts, s)
			}
		}
	}
	return texts
}

// HasContentFrame 判断响应里到底有没有内容帧。
//
// 故意不复用 extractResponseText：那个会先 cleanGeminiText 掉代码产物，一个纯代码
// 产物的回复在它眼里是空的，但那明明是上游正常出了内容。这里只问"有没有帧"，
// 判断的是链路成没成功，不是内容合不合用。
func HasContentFrame(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		frame := ParseStreamFrame(line)
		if len(frame.Texts()) > 0 || frame.Reasoning() != "" {
			return true
		}
	}
	return false
}

// ExtractResponseText parses StreamGenerate's wrb.fr stream and returns the
// last non-empty text chunk (matches Python extract_response_text behavior).
func ExtractResponseText(raw string) string {
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		frame := ParseStreamFrame(lines[i])
		texts := frame.Texts()
		for j := len(texts) - 1; j >= 0; j-- {
			if strings.TrimSpace(texts[j]) == "" {
				continue
			}
			text := frame.RenderedTexts(true)[j]
			cleaned := cleanGeminiText(text)
			if cleaned == "" {
				// 仅含代码执行产物时，去掉标记并保留代码和输出。
				cleaned = strings.TrimSpace(codeMarkerRe.ReplaceAllString(text, "```$1"))
			}
			return cleaned
		}
	}
	return ""
}

var codeArtifactRe = regexp.MustCompile("(?s)```(?:python|javascript|text)\\?code_(?:reference|stdout)&code_event_index=\\d+\\n.*?```\\n?")

// codeMarkerRe 只匹配代码产物的**开围栏标记**（```python?code_reference&code_event_index=N），
// 用于清洗后为空时的回退：把标记降级成普通 ```python，保留代码/结果不整条清空。
var codeMarkerRe = regexp.MustCompile("```(python|javascript|text)\\?code_(?:reference|stdout)&code_event_index=\\d+")

func cleanGeminiText(text string) string {
	return strings.TrimSpace(codeArtifactRe.ReplaceAllString(text, ""))
}

func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ProbeResult 是 admin 测试接口返回的连通性诊断结果。
type ProbeResult struct {
	OK           bool   `json:"ok"`
	Status       string `json:"status"` // "success" / "blocked_sorry" / "rate_limited" / "upstream_error" / "network_error"
	HTTPCode     int    `json:"http_code"`
	TotalMs      int64  `json:"total_ms"`
	ProxyID      int64  `json:"proxy_id"`
	ProxyName    string `json:"proxy_name"`
	UseDirect    bool   `json:"use_direct"`
	ResponseText string `json:"response_text"` // 截断到 200 字符
	UpstreamSnip string `json:"upstream_snip"` // 上游原始响应前 300 字符
	Diagnostic   string `json:"diagnostic"`    // 中文诊断说明
	Impersonate  string `json:"impersonate"`
}

// Text 返回已经发出的正文快照。
func (d *DeltaTracker) Text() string { return d.emitted }
