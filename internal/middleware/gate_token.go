package middleware

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"auto-dba/internal/config"
	"auto-dba/internal/store"
)

const gateTokenHeader = "X-Gate-Token"

// GateToken 只接受配置里的只读门禁令牌。个人访问令牌和浏览器会话不能代替。
func GateToken() gin.HandlerFunc {
	return func(c *gin.Context) {
		got := gateCredential(c)
		want := ""
		if live := config.Live(); live != nil {
			want = strings.TrimSpace(live.Gate.Token)
		}
		if want == "" || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			msg := "未提供门禁令牌"
			if got != "" && strings.HasPrefix(got, store.PATPrefix) {
				msg = "个人访问令牌不能调用门禁"
			} else if got != "" {
				msg = "门禁令牌无效"
			}
			c.JSON(http.StatusUnauthorized, gin.H{"message": msg})
			c.Abort()
			return
		}
		c.Next()
	}
}

func gateCredential(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	if tok := strings.TrimSpace(c.GetHeader(gateTokenHeader)); tok != "" {
		return tok
	}
	h := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(h) >= 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
