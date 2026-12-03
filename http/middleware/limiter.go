package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
)

// AdminLoginIPBan applies the password login ban to the admin entry points.
func AdminLoginIPBan() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !global.LoginLimiter.BanUntil(c.ClientIP()).IsZero() {
			response.Fail(c, http.StatusLocked, response.TranslateMsg(c, "Banned"))
			c.Abort()
			return
		}
		c.Next()
	}
}
