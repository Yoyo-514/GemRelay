package pool

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"gemrelay/internal/config"
	"gemrelay/internal/cookies"
	"gemrelay/internal/storage"
)

// CookieAccount 是 cookie 池里的一行：一个 Google 登录态账号。
type CookieAccount struct {
	ID         int64  `json:"id"`
	Label      string `json:"label"`
	Cookie     string `json:"cookie"` // 完整串，API 层按需脱敏后再返回
	Status     string `json:"status"`
	Note       string `json:"note"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
	LastOkAt   int64  `json:"last_ok_at"`
	LastError  string `json:"last_error"`
	FailCount  int64  `json:"fail_count"`
	ProxyID    int64  `json:"proxy_id"` // 绑定的出口，0 = 还没绑
	AuthUser   int    `json:"authuser"` // 浏览器内 Google 登录账号序号
}

// AccountAdd 往池里插一条。cookie 必须能取到非空的 SAPISID。
// 这是面板/API 手工添加走的路，用户当场看得到错误提示，拦下来是对的。
//
// 判据是**取不取得到值**，不是"字符串里出没出现过 SAPISID"：后者会把
// 一份没填的逐项模板（键名在、值全空）放进池子，存成一整段 JSON，
// 之后每次轮到它都注定失败。
func AccountAdd(label, cookie, note string, authUser int) (int64, error) {
	if err := validateAuthUser(authUser); err != nil {
		return 0, err
	}
	c, ok := cookies.Normalize(cookie, "手工添加的 cookie")
	if !ok {
		return 0, fmt.Errorf("cookie 解析失败：既不是 \"k=v; k=v\" 串，也不是可识别的 JSON")
	}
	if cookies.SAPISID(c) == "" {
		return 0, fmt.Errorf("cookie 里没有 SAPISID，多半没复制全（需要 gemini.google.com 下的完整 cookie，至少含 SID / HSID / SSID / APISID / SAPISID / __Secure-1PSID）")
	}
	return accountInsert(label, c, note, authUser)
}

// accountAdopt 是启动时导入既有配置专用的：**不做 SAPISID 检查**。
//
// 判据是「升级不能改变用户已有配置的可用性」。缺 SAPISID 的 cookie 在旧版是被
// 原样当 Cookie 头发出去的（只是算不出 SAPISIDHASH 授权头），能不能用由上游说了算 ——
// 不该在升级时被我们新加的校验拦下来，让用户悄无声息地退回匿名。只警告，
// 健康度会在面板上如实体现。
func accountAdopt(label, cookie, note string) (int64, error) {
	cookie, ok := cookies.Normalize(cookie, label)
	if !ok {
		return 0, fmt.Errorf("cookie 解析失败")
	}
	if cookies.SAPISID(cookie) == "" {
		config.Logf("[cookie] %s 里没有 SAPISID，算不出 SAPISIDHASH 授权头，可能只当匿名处理；"+
			"先按原样导入，请到面板核对", label)
	}
	return accountInsert(label, cookie, note, 0)
}

// ErrInvalidAccount 标识管理输入错误，与数据库写入失败区分。
var ErrInvalidAccount = errors.New("invalid account input")

func validateAuthUser(authUser int) error {
	if authUser < 0 || authUser > 9 {
		return fmt.Errorf("%w: 账号序号 %d 超出允许范围 [0, 9]", ErrInvalidAccount, authUser)
	}
	return nil
}

func accountInsert(label, cookie, note string, authUser int) (int64, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return 0, fmt.Errorf("cookie 不能为空")
	}
	return storage.InsertID(
		`INSERT INTO accounts(label, cookie, status, note, created_at, authuser) VALUES (?,?,?,?,?,?)`,
		strings.TrimSpace(label), cookie, "enabled", strings.TrimSpace(note), time.Now().Unix(), authUser)
}

// AccountList 返回池里全部账号，按 id 升序。
func AccountList() []CookieAccount {
	rows, err := storage.DB().Query(
		`SELECT id, label, cookie, status, note, created_at, last_used_at, last_ok_at, last_error, fail_count, proxy_id, authuser
		 FROM accounts ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []CookieAccount
	for rows.Next() {
		var a CookieAccount
		if err := rows.Scan(&a.ID, &a.Label, &a.Cookie, &a.Status, &a.Note,
			&a.CreatedAt, &a.LastUsedAt, &a.LastOkAt, &a.LastError, &a.FailCount, &a.ProxyID, &a.AuthUser); err != nil {
			continue
		}
		out = append(out, a)
	}
	return out
}

// AccountByID 按 id 取一条，取不到返回 nil。
//
// 轮转会把新 cookie 写回库里，之后要用**库里那份**继续发请求 —— 手上那个
// CookieAccount 是轮转之前的快照，接着用等于把刚刷新的值扔掉。
func AccountByID(id int64) *CookieAccount {
	var a CookieAccount
	err := storage.DB().QueryRow(
		`SELECT id, label, cookie, status, note, created_at, last_used_at, last_ok_at, last_error, fail_count, proxy_id, authuser
		 FROM accounts WHERE id=?`, id).
		Scan(&a.ID, &a.Label, &a.Cookie, &a.Status, &a.Note,
			&a.CreatedAt, &a.LastUsedAt, &a.LastOkAt, &a.LastError, &a.FailCount, &a.ProxyID, &a.AuthUser)
	if err != nil {
		return nil
	}
	return &a
}

// AccountDelete 删除一条。
func AccountDelete(id int64) error {
	_, err := storage.DB().Exec(`DELETE FROM accounts WHERE id=?`, id)
	return err
}

// AccountSetStatus 改状态（enabled / disabled）。
func AccountSetStatus(id int64, status string) error {
	if status != "enabled" && status != "disabled" {
		return fmt.Errorf("非法状态 %q", status)
	}
	_, err := storage.DB().Exec(`UPDATE accounts SET status=? WHERE id=?`, status, id)
	return err
}

// AccountPatch 只修改本次提交的账号字段。
type AccountPatch struct {
	Label    *string `json:"label"`
	Note     *string `json:"note"`
	Status   *string `json:"status"`
	AuthUser *int    `json:"authuser"`
	ProxyID  *int64  `json:"proxy_id"`
}

// AccountUpdate 校验完整输入后，一次写入本次编辑的全部字段。
func AccountUpdate(id int64, patch AccountPatch) error {
	if patch.AuthUser != nil {
		if err := validateAuthUser(*patch.AuthUser); err != nil {
			return err
		}
	}
	if patch.Status != nil && *patch.Status != "enabled" && *patch.Status != "disabled" {
		return fmt.Errorf("%w: 非法状态 %q", ErrInvalidAccount, *patch.Status)
	}
	if patch.ProxyID != nil {
		id := *patch.ProxyID
		if id < 0 || (id > 0 && !proxyExists(id)) {
			return fmt.Errorf("%w: 代理 #%d 不存在", ErrInvalidAccount, id)
		}
	}
	var fields []string
	var args []any
	if patch.Label != nil {
		fields = append(fields, "label=?")
		args = append(args, strings.TrimSpace(*patch.Label))
	}
	if patch.Note != nil {
		fields = append(fields, "note=?")
		args = append(args, strings.TrimSpace(*patch.Note))
	}
	if patch.Status != nil {
		fields = append(fields, "status=?")
		args = append(args, *patch.Status)
	}
	if patch.AuthUser != nil {
		fields = append(fields, "authuser=?")
		args = append(args, *patch.AuthUser)
	}
	if patch.ProxyID != nil {
		fields = append(fields, "proxy_id=?")
		args = append(args, *patch.ProxyID)
	}
	if len(fields) == 0 {
		return nil
	}
	args = append(args, id)
	_, err := storage.DB().Exec("UPDATE accounts SET "+strings.Join(fields, ", ")+" WHERE id=?", args...)
	return err
}

// AccountCount 返回 (总数, enabled 数)。
func AccountCount() (int, int) {
	var total, enabled int
	_ = storage.DB().QueryRow(`SELECT COUNT(*), SUM(CASE WHEN status='enabled' THEN 1 ELSE 0 END) FROM accounts`).
		Scan(&total, &enabled)
	return total, enabled
}

// kv 里记迁移/播种状态的键。
const (
	kvLegacyCookieDone = "legacy_single_cookie_migrated"
	kvSeededCookieID   = "seeded_cookie_id"
	kvSeededCookieVal  = "seeded_cookie_value"
)

// SeedCookiesFromConfig 把启动参数和历史遗留的单 cookie 并进 cookie 池。
//
// cookie 原来也有两个入口：cookie 池，和「设置」页那个池空时才用的单 cookie 输入
// （值存 kv 的 google_cookie，或来自 --cookie-file）。跟静态代理同一个毛病 ——
// 单 cookie 路径返回的账号 ID 是 0，而 markAccountResult 开头就是 id<=0 直接返回，
// 于是**健康度一个字都不写**：fail_count 恒为 0、last_ok_at 恒为空，也没有轮转。
//
//   - kv 里的 google_cookie：一次性迁入，用独立标记记"迁过了"，原值不动
//   - cfg.CookieFile（--cookie-file）：声明式跟随，内容变了替换同一条记录
func SeedCookiesFromConfig() {
	migrateLegacyCookie()
	syncSeededCookieFile()
}

// migrateLegacyCookie 一次性把 kv 里遗留的单 cookie 搬进池子。
// 三条保命规则：走 accountAdopt 不做 SAPISID 校验（旧路径不校验，升级不该改变
// 可用性）、入池成功才标记完成、不去动 kv 里原来的值（回滚到旧版仍可用）。
func migrateLegacyCookie() {
	if storage.GetValue(kvLegacyCookieDone) == "1" {
		return
	}
	raw := strings.TrimSpace(storage.GetValue("google_cookie"))
	if raw == "" {
		_ = storage.SetValue(kvLegacyCookieDone, "1")
		return
	}
	cookie, ok := cookies.Normalize(raw, "「设置」页的单 cookie")
	if !ok {
		return
	}
	if !poolHasCookie(cookie) {
		if _, err := accountAdopt("原单 cookie", cookie, "从「设置」页迁入"); err != nil {
			config.Logf("[cookie] 「设置」页的单 cookie 迁入池子失败，原值保留、下次启动重试: %v", err)
			return
		}
		config.Logf("[cookie] 「设置」页的单 cookie 已迁入 cookie 池")
	}
	_ = storage.SetValue(kvLegacyCookieDone, "1")
}

// syncSeededCookieFile 让池子里跟着 --cookie-file 走一条记录。
//
// 跟 --proxy 同一套：文件内容变了就撤下旧的那条再建新的，而不是又加一条。
// 按内容去重挡不住这个 —— 定期轮换 cookie.txt 的部署会一次次往池子里堆死 cookie，
// 而它们仍然 enabled，仍然参与轮转，于是每 N 个请求就有一个注定失败。
// 内容没变时完全不碰池子，面板上的增删改停用都以面板为准。
func syncSeededCookieFile() {
	var cur string
	if config.Startup().CookieFile != "" {
		data, err := os.ReadFile(config.Startup().CookieFile)
		if err != nil {
			// 读不到就当没配过：宁可保持现状，也不能因为容器少挂一个卷
			// 就把用户在用的 cookie 撤下来。
			config.Logf("[cookie] 读不了 --cookie-file %s，池子保持不变: %v", config.Startup().CookieFile, err)
			return
		}
		cur = strings.TrimSpace(string(data))
	}
	if cur != "" {
		if c, ok := cookies.Normalize(cur, "--cookie-file"); ok {
			cur = c
		} else {
			return
		}
	}

	prev := storage.GetValue(kvSeededCookieVal)
	if cur == prev {
		return
	}
	dropSeededCookie(prev)
	if cur == "" {
		_ = storage.SetValue(kvSeededCookieVal, "")
		_ = storage.SetValue(kvSeededCookieID, "")
		config.Logf("[cookie] --cookie-file 已移除，对应的池子记录一并撤下")
		return
	}
	if poolHasCookie(cur) {
		_ = storage.SetValue(kvSeededCookieVal, cur)
		_ = storage.SetValue(kvSeededCookieID, "")
		return
	}
	id, err := accountAdopt("cookie-file", cur, "来自 --cookie-file")
	if err != nil {
		config.Logf("[cookie] --cookie-file 入池失败: %v", err)
		return
	}
	_ = storage.SetValue(kvSeededCookieVal, cur)
	_ = storage.SetValue(kvSeededCookieID, strconv.FormatInt(id, 10))
	config.Logf("[cookie] --cookie-file 的 cookie 已加入 cookie 池")
}

// dropSeededCookie 撤掉上一次由 --cookie-file 建的那条。
// 只在内容还是我们写进去的那份时才删——用户在面板改过就说明他接管了。
func dropSeededCookie(prevCookie string) {
	idStr := storage.GetValue(kvSeededCookieID)
	if idStr == "" || prevCookie == "" {
		return
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		return
	}
	for _, a := range AccountList() {
		if a.ID == id {
			if a.Cookie == prevCookie {
				if err := AccountDelete(id); err != nil {
					config.Logf("[cookie] 撤下旧的 --cookie-file 记录失败: %v", err)
				}
			}
			return
		}
	}
}

func poolHasCookie(cookie string) bool {
	for _, a := range AccountList() {
		if a.Cookie == cookie {
			return true
		}
	}
	return false
}

// pickMu 把「SELECT 最久未用的号 + UPDATE 标记它刚用过」串成原子操作。
// 不加锁时两个并发请求会 SELECT 到同一个"最久未用"的号、各自 UPDATE，于是同一瞬间
// 双双用它，轮转形同虚设（CLAUDE.md 记的已知缺陷）。本进程内一把锁就够——限流器、
// 轮转调度、代理池都是进程内状态，这个反代天生单实例，不存在跨进程并发挑号；也就
// 不必为此上跨方言的事务/行锁（sqlite 无 FOR UPDATE、mysql 无 RETURNING，那条路
// 全是方言分支）。挑号只是一次极快的 SELECT+UPDATE，串行化的争用可忽略。
var pickMu sync.Mutex

// PickCookieAccount 从池里挑一个 enabled 账号，按 last_used_at 最久优先，
// 挑中后立刻把 last_used_at 记为现在（下次轮到别人）。池空返回 (nil,false)。
func PickCookieAccount() (*CookieAccount, bool) {
	return PickCookieAccountExcept(nil)
}

// PickCookieAccountExcept 同上，但跳过本次已经试过的账号。
//
// 存在的理由：一个 cookie 失效不该让整个请求失败。池子里 2 个号坏 1 个，
// 轮转会让大约一半请求撞上坏号 —— 表现就是"成功率莫名其妙很低"，而每次失败
// 看起来都像是上游的问题。
func PickCookieAccountExcept(skip map[int64]bool) (*CookieAccount, bool) {
	return PickCookieAccountByPriority(skip, nil)
}

// PickCookieAccountByPriority 在原有健康度、轮转顺序上优先选分数较高的账号。
// priority 从内存快照计算分数；负分排除候选，同分保持原顺序。
// 选号与使用时间写入由同一把锁保护，网络补查由 gateway 在返回后启动。
func PickCookieAccountByPriority(skip map[int64]bool, priority func(CookieAccount) int) (*CookieAccount, bool) {
	pickMu.Lock()
	defer pickMu.Unlock()
	// 健康的排前面，同样健康的按最久未用轮转。
	//
	// 不这么排的话坏号会跟好号平起平坐地轮到，而挑到坏号时它没有绑定的出口，
	// 出口就按"无偏好"选了；等换号换到好号，出口已经定死 —— 于是好号的出口
	// 粘性被坏号带偏。实测 1 好 2 坏时出口在两个代理间对半分。
	rows, err := storage.DB().Query(
		`SELECT id, label, cookie, status, note, created_at, last_used_at, last_ok_at, last_error, fail_count, proxy_id, authuser
		 FROM accounts WHERE status='enabled' ORDER BY fail_count ASC, last_used_at ASC, id ASC`)
	if err != nil {
		config.Logf("[db] 查询候选账号失败: %v", err)
		return nil, false
	}
	defer rows.Close()
	var picked *CookieAccount
	best := 0
	for rows.Next() {
		var a CookieAccount
		if err := rows.Scan(&a.ID, &a.Label, &a.Cookie, &a.Status, &a.Note,
			&a.CreatedAt, &a.LastUsedAt, &a.LastOkAt, &a.LastError, &a.FailCount, &a.ProxyID, &a.AuthUser); err != nil {
			config.Logf("[db] 读取候选账号失败: %v", err)
			return nil, false
		}
		if skip[a.ID] {
			continue
		}
		score := 0
		if priority != nil {
			score = priority(a)
			if score < 0 {
				continue
			}
		}
		if picked == nil || score > best {
			copy := a
			picked, best = &copy, score
		}
		if priority == nil {
			break // 开关关闭时仍只读第一个可用候选。
		}
	}
	if err := rows.Err(); err != nil {
		config.Logf("[db] 遍历候选账号失败: %v", err)
		return nil, false
	}
	// SQLite 单连接下，必须先关闭游标再写入。
	if err := rows.Close(); err != nil {
		config.Logf("[db] 关闭候选账号查询失败: %v", err)
		return nil, false
	}
	if picked == nil {
		return nil, false
	}
	now := time.Now().Unix()
	result, err := storage.DB().Exec(`UPDATE accounts SET last_used_at=? WHERE id=? AND status='enabled'`, now, picked.ID)
	if err != nil {
		config.Logf("[db] 更新账号 #%d 使用时间失败: %v", picked.ID, err)
		return nil, false
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		config.Logf("[db] 账号 #%d 使用时间未更新，账号可能已被删除或停用: %v", picked.ID, err)
		return nil, false
	}
	picked.LastUsedAt = now
	return picked, true
}

// MarkCookieByStatus 按上游返回回写 cookie 健康度。
//
// 只把明确的鉴权失败（401/403）算作 cookie 的错。网络错误、代理失败、302 → sorry
// （IP 被 Google 拦）一律不计——实测住宅代理出口退化率高达 75%，把这些算进
// fail_count 会让它变成代理噪音，好 cookie 会被误伤成"失败最多"。
//
// statusCode 为 0 表示压根没拿到响应（网络层失败）。
func MarkCookieByStatus(id int64, statusCode int, errStr string) {
	switch {
	case statusCode == 200:
		MarkAccountResult(id, true, "")
	case statusCode == 401 || statusCode == 403:
		MarkAccountResult(id, false, errStr)
	default:
		// 其余情况责任不在 cookie，不动它的健康度
	}
}

// MarkAccountResult 请求结束后回写结果：成功清零 fail_count 并记 last_ok_at；
// 失败累加 fail_count 并记 last_error。
//
// 注意 last_ok_at 的语义是"这个 cookie 参与的请求成功过"，**不等于"cookie 仍然
// 有效"**：cookie 过期后 Gemini 不报错，只是把你当匿名用户，纯文本请求照样 200。
// 要真正验有效性，最省事的判据是请求 gemini-3.1-pro：cookie 有效时服务端回报
// "3.1 Pro" 并带思考链，失效时静默降级成 3.5 Flash-Lite。（xsrf.go 取 token 时
// 若页面里没有 SNlM0e，也会当场判定 cookie 失效。）
func MarkAccountResult(id int64, ok bool, errStr string) {
	if id <= 0 {
		return
	}
	if ok {
		_, err := storage.DB().Exec(
			`UPDATE accounts SET last_ok_at=?, fail_count=0, last_error='' WHERE id=?`,
			time.Now().Unix(), id)
		if err != nil {
			config.Logf("[db] 更新账号 #%d 成功状态失败: %v", id, err)
		}
		return
	}
	_, err := storage.DB().Exec(
		`UPDATE accounts SET fail_count=fail_count+1, last_error=? WHERE id=?`,
		errStr, id)
	if err != nil {
		config.Logf("[db] 更新账号 #%d 失败状态失败: %v", id, err)
		return
	}
	autoDisableIfDead(id)
}

// maxCookieAuthFailures 是连续几次鉴权失败之后自动停用账号。
//
// 只有 401/403 会累加 fail_count（见 markCookieByStatus），网络错误和被 Google 拦
// 都不算，所以连着 3 次基本等于 cookie 真的没了。取 3 不取 1：偶发的 XSRF 页面抖动
// 也会走到这条路上，一次就停用会误伤。
const maxCookieAuthFailures = 3

// autoDisableIfDead 把连续失败到头的账号停用。
//
// 为什么要自动停：挑号是 `ORDER BY fail_count ASC` ——坏号排在最后，但**池子里只剩
// 坏号时它照样会被选中**，于是每个请求都要把它试一遍才轮到报错。而 fail_count 只有
// 成功才清零，死号永远不会自己好，等于让每个请求都为它付一次 XSRF 往返。
//
// 停用而不是删除：cookie 是用户导入的数据，判断可能出错（比如出口连续被拦也可能
// 表现成鉴权失败），留着让用户在面板上看到并自己决定。
func autoDisableIfDead(id int64) {
	var fails int64
	var status string
	err := storage.DB().QueryRow(`SELECT fail_count, status FROM accounts WHERE id=?`, id).
		Scan(&fails, &status)
	if err != nil || status != "enabled" || fails < maxCookieAuthFailures {
		return
	}
	if _, err := storage.DB().Exec(
		`UPDATE accounts SET status='disabled' WHERE id=? AND status='enabled'`, id); err == nil {
		config.Logf("[cookie] 账号 #%d 连续 %d 次鉴权失败，已自动停用", id, fails)
	}
}

// CookieCheck 是一次 cookie 有效性检测的结果。
type CookieCheck struct {
	OK        bool   `json:"ok"`
	Detail    string `json:"detail"`
	ProxyName string `json:"proxy_name"`
	TookMs    int64  `json:"took_ms"`
}

// BindAccountProxy 只为未绑定或原出口失效的账号记录新出口，不覆盖健康绑定。
// 条件更新避免并发请求用旧快照覆盖已经建立的绑定。
func BindAccountProxy(accountID, previousProxyID, proxyID int64) {
	if accountID <= 0 || previousProxyID == proxyID || proxyUsableByID(previousProxyID) {
		return
	}
	_, err := storage.DB().Exec(`UPDATE accounts SET proxy_id=? WHERE id=? AND proxy_id=?`,
		proxyID, accountID, previousProxyID)
	if err != nil {
		config.Logf("[db] 保存账号 #%d 代理绑定失败: %v", accountID, err)
	}
}

// AccountDisplayName 面板/记录里显示的账号名，没填标签就用 #id。
func AccountDisplayName(a *CookieAccount) string {
	if a.Label != "" {
		return a.Label
	}
	return fmt.Sprintf("#%d", a.ID)
}

// UpdateAccountCookie 把刷新后的 cookie 写回账号。
//
// 写之前先比对身份：合并 Set-Cookie 时上游理论上可以把整套会话换掉（比如响应里
// 带了另一个账号的 SID），照单全收就等于把 A 号的凭据写进 B 号那一行。之后这个号
// 在面板上显示的还是原来的标签，实际发出去的却是别人的会话，而且**完全静默**。
// 身份对不上就不写，宁可让这次刷新白费。
func UpdateAccountCookie(id int64, cookie string) {
	if id <= 0 || cookie == "" {
		return
	}
	var cur string
	if err := storage.DB().QueryRow(`SELECT cookie FROM accounts WHERE id=?`, id).Scan(&cur); err == nil {
		if got, want := cookies.CookieIdentity(cookie), cookies.CookieIdentity(cur); got != want {
			config.Logf("[cookie] 账号 #%d 的刷新结果身份对不上，已丢弃不写回", id)
			return
		}
	}
	if _, err := storage.DB().Exec(`UPDATE accounts SET cookie=? WHERE id=?`, cookie, id); err != nil {
		config.Logf("[db] 保存账号 #%d 刷新凭证失败: %v", id, err)
	}
}

// Health 返回账号当前的派生健康度，不包含凭据。
func (a CookieAccount) Health() string {
	switch {
	case a.FailCount > 0:
		return "dead"
	case a.Status != "enabled":
		return "disabled"
	case a.LastOkAt == 0:
		return "unknown"
	default:
		return "ok"
	}
}
