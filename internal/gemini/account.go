package gemini

import (
	"strconv"
	"strings"
)

// AccountBase 返回实际 Google 登录账号对应的网页路径。
func AccountBase(authUser int) string {
	base := "https://gemini.google.com"
	if authUser > 0 {
		base += "/u/" + strconv.Itoa(authUser)
	}
	return base
}

// SetAuthUserHeaders 将请求头与账号路径对齐。
func SetAuthUserHeaders(headers map[string]string, authUser int) {
	headers["X-Goog-AuthUser"] = strconv.Itoa(authUser)
	headers["Referer"] = AccountBase(authUser) + "/app"
}

// withAuthUserQuery 只追加账号参数，保留下载 token 的原始查询编码。
func withAuthUserQuery(rawURL string, authUser int) string {
	if authUser == 0 {
		return rawURL
	}
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	return rawURL + sep + "authuser=" + strconv.Itoa(authUser)
}
