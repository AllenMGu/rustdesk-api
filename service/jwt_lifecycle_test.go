package service

import (
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestSessionExpirySingleSource 回归 Issue #30 16：会话生命周期只有一个
// 来源——app.token-expire 优先，jwt.expire-duration 仅作旧配置回退，
// 都缺省时用七天默认值。
func TestSessionExpirySingleSource(t *testing.T) {
	c := &config.Config{}
	if c.SessionExpiry() != config.DefaultSessionExpiry {
		t.Fatalf("unset config must fall back to %v, got %v", config.DefaultSessionExpiry, c.SessionExpiry())
	}
	c.Jwt.ExpireDuration = 24 * time.Hour
	if c.SessionExpiry() != 24*time.Hour {
		t.Fatal("legacy jwt.expire-duration must act as the fallback")
	}
	c.App.TokenExpire = 2 * time.Hour
	if c.SessionExpiry() != 2*time.Hour {
		t.Fatal("app.token-expire must take precedence over jwt.expire-duration")
	}
}

// TestRefreshCapsAtJwtExpiry 回归 Issue #30 16：数据库会话续期不得超出
// JWT 签名过期时间这一固定上限，避免"数据库说会话存活、签名已拒绝同一
// 令牌"的分叉。
func TestRefreshCapsAtJwtExpiry(t *testing.T) {
	setupLoginTestEnv(t, "file:jwt_refresh_cap?mode=memory&cache=shared")
	// 签名上限 30 分钟；会话配置 168 小时。
	Jwt = jwt.NewJwt("lifecycle-test-key", 30*time.Minute)
	Config.App.TokenExpire = 168 * time.Hour

	user := model.User{Username: "refresher", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	token := Jwt.GenerateToken(user.Id)
	ut := &model.UserToken{
		UserId:    user.Id,
		Token:     token,
		ExpiredAt: time.Now().Add(5 * time.Minute).Unix(),
	}
	if err := DB.Create(ut).Error; err != nil {
		t.Fatal(err)
	}

	(&UserService{}).RefreshAccessToken(ut)

	if ut.ExpiredAt > time.Now().Add(30*time.Minute+10*time.Second).Unix() {
		t.Fatalf("refresh extended the session beyond the JWT signature bound: %d", ut.ExpiredAt)
	}
	var stored model.UserToken
	if err := DB.First(&stored, ut.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.ExpiredAt != ut.ExpiredAt {
		t.Fatal("refresh did not persist the capped expiry")
	}
	// 签名上限尚未到达：令牌仍有效，会话存活。
	if _, err := Jwt.ParseToken(token); err != nil {
		t.Fatalf("token rejected before its signature bound: %v", err)
	}
}

// TestOpaqueTokenRefreshUncapped 验证无 JWT key 的不透明令牌路径没有签名
// 上限：续期保持完整的滑动窗口。
func TestOpaqueTokenRefreshUncapped(t *testing.T) {
	setupLoginTestEnv(t, "file:jwt_refresh_opaque?mode=memory&cache=shared")
	Jwt = &jwt.Jwt{} // 空 Key → 不透明令牌
	Config.App.TokenExpire = 168 * time.Hour

	user := model.User{Username: "opaque-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	ut := &model.UserToken{
		UserId:    user.Id,
		Token:     "opaque-session-token",
		ExpiredAt: time.Now().Add(5 * time.Minute).Unix(),
	}
	if err := DB.Create(ut).Error; err != nil {
		t.Fatal(err)
	}

	(&UserService{}).RefreshAccessToken(ut)

	if ut.ExpiredAt < time.Now().Add(167*time.Hour).Unix() {
		t.Fatalf("opaque token refresh was capped without a signature bound: %d", ut.ExpiredAt)
	}
}

// TestRevokedSessionRejectedDespiteValidJwt 回归 Issue #30 16：登出与批量
// 撤销在 API 侧 fail closed——即使 JWT 签名在过期前仍然有效，数据库行被
// 删除/撤销后会话立即不可用。
func TestRevokedSessionRejectedDespiteValidJwt(t *testing.T) {
	setupLoginTestEnv(t, "file:jwt_revocation?mode=memory&cache=shared")
	Jwt = jwt.NewJwt("lifecycle-revoke-key", time.Hour)
	Config.App.TokenExpire = time.Hour

	user := model.User{Username: "revoked-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	token := Jwt.GenerateToken(user.Id)
	ut := &model.UserToken{
		UserId:    user.Id,
		Token:     token,
		ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}
	if err := DB.Create(ut).Error; err != nil {
		t.Fatal(err)
	}
	us := &UserService{}

	// 会话存活。
	u, _ := us.InfoByAccessToken(token)
	if u.Id != user.Id {
		t.Fatal("session was not authenticated before revocation")
	}

	// 登出撤销。
	if err := us.Logout(&user, token); err != nil {
		t.Fatal(err)
	}
	// JWT 签名本身仍然有效（无状态），但 API 侧必须拒绝。
	if _, err := Jwt.ParseToken(token); err != nil {
		t.Fatalf("jwt unexpectedly invalid after logout: %v", err)
	}
	u, _ = us.InfoByAccessToken(token)
	if u.Id != 0 {
		t.Fatal("logged-out session still authenticated")
	}

	// 批量撤销同样 fail closed。
	token2 := Jwt.GenerateToken(user.Id)
	ut2 := &model.UserToken{UserId: user.Id, Token: token2, ExpiredAt: time.Now().Add(time.Hour).Unix()}
	if err := DB.Create(ut2).Error; err != nil {
		t.Fatal(err)
	}
	if err := us.BatchDeleteUserToken([]uint{ut2.Id}); err != nil {
		t.Fatal(err)
	}
	u, _ = us.InfoByAccessToken(token2)
	if u.Id != 0 {
		t.Fatal("batch-revoked session still authenticated")
	}
}
