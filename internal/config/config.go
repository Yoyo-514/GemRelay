package config

import (
	"encoding/json"
	"fmt"
	"os"
)

type Config struct {
	Port                 int    `json:"port"`
	Host                 string `json:"host"`
	RetryAttempts        int    `json:"retry_attempts"`
	RetryDelaySec        int    `json:"retry_delay_sec"`
	RetryOnTimeout       bool   `json:"retry_on_timeout"`
	RequestTimeout       int    `json:"request_timeout_sec"`
	StreamIdleTimeoutSec int    `json:"stream_idle_timeout_sec"`
	StreamKeepaliveSec   int    `json:"stream_keepalive_sec"`
	GeminiBL             string `json:"gemini_bl"`
	DefaultModel         string `json:"default_model"`
	LogRequests          bool   `json:"log_requests"`
	CookieFile           string `json:"cookie_file"`
	Proxy                string `json:"proxy"` // 只用于启动时播种代理池，见 seedProxiesFromConfig
	Impersonate          string `json:"impersonate"`
	DBPath               string `json:"db_path"`
	AdminToken           string `json:"admin_token"`
	AdminEnabled         bool   `json:"admin_enabled"`
	RetentionDays        int    `json:"retention_days"`

	// Per-IP rate limit (一个 slot = 直连/或一个代理),0 表示不限。
	// 默认值取实测区间 80-180 的下沿，详见 ratelimit.go 的说明。
	PerIPConcurrent int `json:"per_ip_concurrent"` // 瞬时并发上限
	PerIPRPM        int `json:"per_ip_rpm"`        // 每分钟请求上限
	PerIPRPH        int `json:"per_ip_rph"`        // 每小时请求上限

	// 代理连续失败熔断后隔多久放回池子（分钟），0 = 不恢复。
	ProxyCooldownMin int `json:"proxy_cooldown_min"`
	// 代理池无可用出口时是否退回直连。默认 false。
	FallbackDirect     bool `json:"fallback_direct"`
	StrictProxyBinding bool `json:"strict_proxy_binding"`
	// cookie 失效时是否降级成匿名继续跑。默认 false。
	FallbackAnon bool `json:"fallback_anon"`
	// 是否自动从 /app 页面抓最新 bl 版本号。默认 true。
	GeminiBLAuto bool `json:"gemini_bl_auto"`
	// 单次请求 prompt 的 UTF-8 字节上限，0 = 不限。
	MaxPromptBytes int `json:"max_prompt_bytes"`
	// 是否走 Gemini 原生 conversation_id 服务端多轮。默认 false，见 conversation.go。
	MultiTurn bool `json:"multi_turn"`
	// 出完结果是否自动删掉 gemini.google.com 上留下的这条会话（#19，rpc GzXR5e）。
	// 只登录态生效（删除要 XSRF）；异步 best-effort，删失败只记日志不影响响应。默认 false。
	AutoDeleteConversation bool `json:"auto_delete_conversation"`
	// 匿名优先（#20）：这次请求不需要登录态能力（纯文本、非思考、无工具、无图）时
	// 不占用 cookie 账号，走匿名省额度；需要登录才挑号。默认 false。见 modelNeedsLogin。
	AnonFirst bool `json:"anon_first"`
	// 临时对话（#34）：发请求时塞 inner[45]=1，走 Gemini 网页端原生「临时对话」——
	// 会话不进账号的会话列表、不用于训练，天然取代 auto_delete_conversation（无需再发删除
	// RPC）。只登录态有意义（匿名本就不落账号）。与 multi_turn 冲突：multi_turn 开着时不发，
	// 见 temporaryChatEligible。默认 false。
	TemporaryChat bool `json:"temporary_chat"`
	// 严格模型校验：上游自报模型与请求不符时明确失败。默认关闭。
	StrictModel            bool   `json:"strict_model"`
	StrictModelCooldownMin int    `json:"strict_model_cooldown_min"`
	ImageUpscale           bool   `json:"image_upscale"`
	SingleTurnProtocol     string `json:"single_turn_protocol"`
	WebChannelAckTimeoutMs int    `json:"webchannel_ack_timeout_ms"`
	WebChannelPromptGapMs  int    `json:"webchannel_prompt_gap_ms"`
	VideoPollAttempts      int    `json:"video_poll_attempts"`
	VideoPollIntervalSec   int    `json:"video_poll_interval_sec"`
	// 按额度跨带选号，默认关闭；轮询仅在管理页可见时运行。
	QuotaAwarePick       bool `json:"quota_aware_pick"`
	QuotaPollIntervalSec int  `json:"quota_poll_interval_sec"`
}

var cfg Config

// Startup 返回进程启动配置；仅在启动装配阶段修改。
func Startup() *Config { return &cfg }

const DefaultModelName = "gemini-3.6-flash"

func defaultConfig() Config {
	return Config{
		Port:           8083,
		Host:           "0.0.0.0",
		RetryAttempts:  3,
		RetryDelaySec:  2,
		RetryOnTimeout: true,
		RequestTimeout: 180,
		GeminiBL:       "boq_gemini-web-uiserver_20261007.01_p0",
		DefaultModel:   DefaultModelName,
		LogRequests:    true,
		CookieFile:     "",
		Proxy:          "",
		Impersonate:    "chrome_146",
		DBPath:         "./data/gemrelay.db",
		AdminToken:     "",
		AdminEnabled:   true,
		RetentionDays:  30,
		// 单出口实测 80-180 次不等（连接策略和出口质量决定），静态 IP 上 188。
		// RPH 取下沿 80 保守留量；按低速率跑的部署可以调高很多 ——
		// 10 次/分钟连打 800 次、跨 110 分钟一次没被拦。
		PerIPConcurrent: 5,
		PerIPRPM:        30,
		PerIPRPH:        80,
		// 实测被拦的出口 106-121 分钟自动恢复，冷却取 120 分钟。
		ProxyCooldownMin: 120,
		FallbackDirect:   false,
		FallbackAnon:     false,
		GeminiBLAuto:     true,
		// 实测上游的墙在约 13 万 UTF-8 字节：129,950 字节中英文各 3/3 过，
		// 135,990 字节各 1/3，141,920 字节各 1/3。取 128000 留一点余量。
		MaxPromptBytes:         128000,
		MultiTurn:              false,
		AutoDeleteConversation: false,
		AnonFirst:              false,
		TemporaryChat:          false,
		QuotaPollIntervalSec:   60,
		StrictModelCooldownMin: 300,
		SingleTurnProtocol:     StreamGenerateProtocol,
		WebChannelAckTimeoutMs: 3000,
		WebChannelPromptGapMs:  500,
		VideoPollAttempts:      45,
		VideoPollIntervalSec:   8,
	}
}

func Load(path string) error {
	cfg = defaultConfig()
	if path == "" {
		if _, err := os.Stat("./config.json"); err == nil {
			path = "./config.json"
		}
	}
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return err
	}
	if err := ValidateWebChannel(cfg.SingleTurnProtocol, cfg.WebChannelAckTimeoutMs, cfg.WebChannelPromptGapMs); err != nil {
		return err
	}
	if cfg.StrictModelCooldownMin < 0 || cfg.StrictModelCooldownMin > 10080 {
		return fmt.Errorf("strict_model_cooldown_min must be within [0, 10080]")
	}
	if cfg.StreamKeepaliveSec < 0 || cfg.StreamKeepaliveSec > 300 {
		return fmt.Errorf("stream_keepalive_sec must be within [0, 300]")
	}
	if cfg.StreamIdleTimeoutSec < 0 || cfg.StreamIdleTimeoutSec > 600 {
		return fmt.Errorf("stream_idle_timeout_sec must be within [0, 600]")
	}
	if cfg.VideoPollAttempts < 1 || cfg.VideoPollAttempts > 120 {
		return fmt.Errorf("video_poll_attempts must be within [1, 120]")
	}
	if cfg.VideoPollIntervalSec < 1 || cfg.VideoPollIntervalSec > 30 {
		return fmt.Errorf("video_poll_interval_sec must be within [1, 30]")
	}
	return nil
}
