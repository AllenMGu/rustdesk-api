package service

import (
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type UserService struct {
}

// InfoById 根据用户id取用户信息
func (us *UserService) InfoById(id uint) *model.User {
	u := &model.User{}
	DB.Where("id = ?", id).First(u)
	return u
}

// InfoByUsername 根据用户名取用户信息
func (us *UserService) InfoByUsername(un string) *model.User {
	u := &model.User{}
	DB.Where("username = ?", un).First(u)
	return u
}

// InfoByEmail 根据邮箱取用户信息
func (us *UserService) InfoByEmail(email string) *model.User {
	u := &model.User{}
	DB.Where("email = ?", email).First(u)
	return u
}

// InfoByOpenid 根据openid取用户信息
func (us *UserService) InfoByOpenid(openid string) *model.User {
	u := &model.User{}
	DB.Where("openid = ?", openid).First(u)
	return u
}

// InfoByUsernamePassword 根据用户名密码取用户信息
func (us *UserService) InfoByUsernamePassword(username, password string, metadata ...EmergencyAuthMetadata) *model.User {
	var auditMeta EmergencyAuthMetadata
	if len(metadata) > 0 {
		auditMeta = metadata[0]
	}
	if AllService != nil && AllService.LdapService != nil {
		// Issue #30 re-review P1-2: the safe recovery state (saved LDAP settings
		// exist but are unreadable/undecryptable) must be handled fail closed
		// BEFORE the Enabled() check. When LDAP is enabled only through saved
		// (admin-page) settings while config.yaml keeps ldap.enable=false,
		// Enabled() falls back to the baseline and the login would silently
		// downgrade to local password authentication. Deny and audit instead.
		if AllService.LdapService.SettingsRecoveryActive() {
			if Logger != nil {
				Logger.Warn("LDAP settings are in safe recovery state; denying password login until the settings file is repaired or removed and the service is restarted")
			}
			if err := us.recordEmergencyAuthAudit(nil, username, auditMeta, emergencyAuthOutcomeDenied, "ldap_settings_recovery"); err != nil && Logger != nil {
				Logger.WithError(err).Error("failed to persist settings-recovery denial audit")
			}
			return &model.User{}
		}
		if AllService.LdapService.Enabled() {
			u, err := AllService.LdapService.Authenticate(username, password)
			if err == nil {
				return u
			}
			if Logger != nil {
				Logger.WithError(err).Warn("LDAP password authentication failed")
			}
			return us.emergencyLocalLogin(username, password, err, auditMeta)
		}
	}
	return us.authenticateLocalPassword(username, password)
}

// InfoByAccesstoken 根据accesstoken取用户信息
func (us *UserService) InfoByAccessToken(token string) (*model.User, *model.UserToken) {
	u := &model.User{}
	ut := &model.UserToken{}
	DB.Where("token = ?", token).First(ut)
	if ut.Id == 0 {
		return u, ut
	}
	if ut.ExpiredAt < time.Now().Unix() {
		return u, ut
	}
	if err := DB.Where("id = ?", ut.UserId).First(u).Error; err != nil {
		return &model.User{}, ut
	}
	if !us.sessionAccountAllowed(u) {
		return &model.User{}, ut
	}
	// Re-read after the directory check: a concurrent revocation must not
	// be hidden by the earlier token lookup.
	if err := DB.Where("id = ? AND token = ? AND expired_at > ?", ut.Id, token, time.Now().Unix()).First(ut).Error; err != nil {
		return &model.User{}, ut
	}
	return u, ut
}

// GenerateToken 生成token。
// 失败关闭：生成失败时返回 error，调用方必须拒绝登录；
// 绝不返回空 token（空 token 行会污染 token 表，且“空 token 无法解析”
// 只是事后失效，不是登录失败的正确语义）。
func (us *UserService) GenerateToken(u *model.User) (string, error) {
	if len(Jwt.Key) > 0 {
		token := Jwt.GenerateToken(u.Id)
		if token == "" {
			return "", errors.New("jwt token generation failed")
		}
		return token, nil
	}
	// No JWT key configured: issue an opaque access token with 256 bits of
	// entropy from a CSPRNG. Tokens must never be derived from user-controlled
	// or time-based input (the previous MD5(username + time) fallback was
	// predictable and not collision-resistant).
	tokenBytes := make([]byte, 32)
	if _, err := crand.Read(tokenBytes); err != nil {
		// A CSPRNG failure indicates a broken system; refuse to issue a token
		// instead of falling back to a predictable value.
		Logger.Errorf("crypto/rand failed while generating access token: %v", err)
		return "", err
	}
	return hex.EncodeToString(tokenBytes), nil
}

// Login stores the session, login log, and any initial device claim together.
// An existing device owner is preserved independently of login success.
func (us *UserService) Login(u *model.User, llog *model.LoginLog) (*model.UserToken, error) {
	if u == nil || u.Id == 0 {
		return nil, errors.New("invalid login account")
	}
	current := &model.User{}
	if err := DB.First(current, u.Id).Error; err != nil {
		return nil, err
	}
	if !us.sessionAccountAllowed(current) {
		return nil, errors.New("account authorization is no longer valid")
	}
	*u = *current
	token, err := us.GenerateToken(u)
	if err != nil {
		return nil, err
	}
	ut := &model.UserToken{
		UserId:     u.Id,
		Token:      token,
		DeviceUuid: strings.TrimSpace(llog.Uuid),
		DeviceId:   strings.TrimSpace(llog.DeviceId),
		ExpiredAt:  us.UserTokenExpireTimestamp(),
	}
	err = DB.Transaction(func(tx *gorm.DB) error {
		if err := claimDeviceOnLogin(tx, ut); err != nil {
			return err
		}
		if err := tx.Create(ut).Error; err != nil {
			return err
		}
		llog.UserTokenId = ut.Id
		return tx.Create(llog).Error
	})
	if err != nil {
		return nil, err
	}
	if ut.PendingClaimUntil > 0 {
		// Run after commit so simultaneous registration and login cannot both
		// miss each other's committed write. Sysinfo can retry on a transient error.
		if err := AllService.PeerService.FinalizeInitialDeviceClaim(ut.DeviceId, ut.DeviceUuid); err != nil {
			Logger.WithError(err).Warn("initial device claim could not be completed after login")
		}
	}
	return ut, nil
}

// CurUser 获取当前用户
func (us *UserService) CurUser(c *gin.Context) *model.User {
	user, _ := c.Get("curUser")
	u, ok := user.(*model.User)
	if !ok {
		return nil
	}
	return u
}

func (us *UserService) List(page, pageSize uint, where func(tx *gorm.DB)) (res *model.UserList) {
	res = &model.UserList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.User{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.Users)
	return
}

// ListDTO is the minimal-field directory projection used by the admin user
// list (Issue #30 finding 07). Contact details and internal remarks stay on
// the admin-only Detail record.
func (us *UserService) ListDTO(page, pageSize uint, where func(tx *gorm.DB)) (res *model.UserDTOList) {
	res = &model.UserDTOList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.User{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	var users []model.User
	tx.Scopes(Paginate(page, pageSize)).Find(&users)
	for i := range users {
		res.Users = append(res.Users, model.NewUserDTO(&users[i]))
	}
	return
}

func (us *UserService) ListByIds(ids []uint) (res []*model.User, err error) {
	// Issue #30 re-review bc961bc6 P2-7: propagate a read failure instead of an
	// empty user set that would silently drop the shared collections whose owners
	// could not be loaded.
	if err = DB.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListByGroupId 根据组id取用户列表
func (us *UserService) ListByGroupId(groupId, page, pageSize uint) (res *model.UserList) {
	res = us.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("group_id = ?", groupId)
	})
	return
}

// ListIdsByGroupId 根据组id取用户id列表
func (us *UserService) ListIdsByGroupId(groupId uint) (ids []uint) {
	DB.Model(&model.User{}).Where("group_id = ?", groupId).Pluck("id", &ids)
	return ids

}

// ListIdAndNameByGroupId 根据组id取用户id和用户名列表
func (us *UserService) ListIdAndNameByGroupId(groupId uint) (res []*model.User) {
	DB.Model(&model.User{}).Where("group_id = ?", groupId).Select("id, username").Find(&res)
	return res
}

// CheckUserEnable 判断用户是否禁用
func (us *UserService) CheckUserEnable(u *model.User) bool {
	return u.Status == model.COMMON_STATUS_ENABLE
}

// validAccountStatus strictly validates the account status enum (Issue #30
// finding 11). Only ENABLE and DISABLED are meaningful: any other value
// would make an account invisible to both CheckUserEnable and the
// effective-admin count, silently producing an account-less administrator.
func validAccountStatus(status model.StatusCode) bool {
	return status == model.COMMON_STATUS_ENABLE || status == model.COMMON_STATUS_DISABLED
}

// lockedEnabledAdminIDs returns the IDs of enabled administrators inside a
// transaction (Issue #30 finding 11). Disabled administrator rows do not
// count as effective coverage. On MySQL/PostgreSQL the rows are locked with
// SELECT ... FOR UPDATE so the last-admin check serializes against
// concurrent deletion/demotion/disablement of other administrators;
// SQLite serializes writers natively.
func lockedEnabledAdminIDs(tx *gorm.DB) ([]uint, error) {
	query := tx.Model(&model.User{}).
		Where("is_admin = ? AND status = ?", true, model.COMMON_STATUS_ENABLE)
	switch tx.Dialector.Name() {
	case "mysql", "postgres":
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var admins []model.User
	if err := query.Find(&admins).Error; err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(admins))
	for i := range admins {
		ids = append(ids, admins[i].Id)
	}
	return ids, nil
}

// otherEnabledAdmins counts enabled administrators other than excludeID.
func otherEnabledAdmins(ids []uint, excludeID uint) int {
	count := 0
	for _, id := range ids {
		if id != excludeID {
			count++
		}
	}
	return count
}

// Create 创建
func (us *UserService) Create(u *model.User) error {
	if !validAccountStatus(u.Status) {
		return errors.New("Invalid account status")
	}
	// The initial username should be formatted, and the username should be unique
	if us.IsUsernameExists(u.Username) {
		return errors.New("UsernameExists")
	}
	u.Username = us.formatUsername(u.Username)
	u.AuthSource = model.AuthSourceLocal
	var err error
	u.Password, err = utils.EncryptPassword(u.Password)
	if err != nil {
		return err
	}
	res := DB.Create(u).Error
	return res
}

// GetUuidByToken 根据token和user取uuid
func (us *UserService) GetUuidByToken(u *model.User, token string) string {
	ut := &model.UserToken{}
	err := DB.Where("user_id = ? and token = ?", u.Id, token).First(ut).Error
	if err != nil {
		return ""
	}
	return ut.DeviceUuid
}

// Logout revokes the matched session. Device ownership outlives sessions.
func (us *UserService) Logout(u *model.User, token string) error {
	return DB.Where("user_id = ? AND token = ?", u.Id, token).Delete(&model.UserToken{}).Error
}

// Delete 删除用户和oauth信息
func (us *UserService) Delete(u *model.User) error {
	if u == nil || u.Id == 0 {
		return errors.New("Invalid user")
	}
	if current := us.InfoById(u.Id); current.Id != 0 {
		u = current
	}
	if u.IsEmergencyAdmin || (AllService.LdapService != nil && AllService.LdapService.IsEmergencyLocalAdminAccount(u)) {
		return errors.New("Emergency local administrator accounts cannot be deleted through the application")
	}
	// Issue #30 finding 11: the last-admin check and the deletion run in one
	// transaction against the committed database state, based on enabled
	// administrators only. Disabled admin rows no longer count as effective
	// coverage, and concurrent deletions serialize on the locked admin rows.
	err := DB.Transaction(func(tx *gorm.DB) error {
		current := &model.User{}
		if err := tx.First(current, u.Id).Error; err != nil {
			return err
		}
		if current.IsAdmin != nil && *current.IsAdmin && current.Status == model.COMMON_STATUS_ENABLE {
			adminIDs, err := lockedEnabledAdminIDs(tx)
			if err != nil {
				return err
			}
			if otherEnabledAdmins(adminIDs, current.Id) == 0 {
				return errors.New("The last admin user cannot be deleted")
			}
		}
		// 删除用户
		if err := tx.Delete(current).Error; err != nil {
			return err
		}
		// 删除关联的 OAuth 信息
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.UserThird{}).Error; err != nil {
			return err
		}
		//  删除关联的ab
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBook{}).Error; err != nil {
			return err
		}
		//  删除关联的abc
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBookCollection{}).Error; err != nil {
			return err
		}
		//  删除关联的abcr
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
			return err
		}
		// Issue #30 re-review d2d12332 #14: delete the PERSONAL sharing rules
		// where the deleted user is the RECIPIENT (ToId). Type=personal (1)
		// scopes to user recipients only, so a GROUP with the same numeric ID
		// (Type=group, equal ToId) is NOT touched. These grants dangle once the
		// recipient is gone; the owner-side rules (user_id, above) are already
		// removed.
		if err := tx.Where("to_id = ? AND type = ?", current.Id, model.ShareAddressBookRuleTypePersonal).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
			return err
		}
		// Issue #30 re-review d2d12332 #14: delete the user's tags in the SAME
		// transaction (user-scoped metadata; leaving them would orphan rows that
		// point at a deleted user / deleted collections).
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.Tag{}).Error; err != nil {
			return err
		}
		// Issue #30 finding 15: revoke the account's sessions in the same
		// transaction so a deleted user can never keep a live session and no
		// orphaned token rows are left behind.
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.UserToken{}).Error; err != nil {
			return err
		}
		// Issue #30 finding 24: revoke the account's peer shares in the same
		// transaction — a deleted user must not leave reachable shares.
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.ShareRecord{}).Error; err != nil {
			return err
		}
		// Issue #30 re-review 3d77c1f8 #14: unlink the user's peers in the SAME
		// transaction. Previously the unlink (PeerService.EraseUserId) ran only
		// after the commit and its error was merely logged — Delete still
		// returned success, so devices could keep pointing at a now-deleted
		// user. Now a failed unlink rolls the whole deletion back and the error
		// reaches the caller, leaving no partially-deleted state.
		if err := tx.Model(&model.Peer{}).Where("user_id = ?", current.Id).Update("user_id", 0).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

// Update 更新
func (us *UserService) Update(u *model.User) error {
	currentUser := us.InfoById(u.Id)
	// Compare the raw username exactly: formatUsername would strip spaces and
	// lowercase, letting a caller smuggle "break glass-admin" or
	// "BREAKGLASS-ADMIN" past the guard while Updates() still persisted the
	// un-normalized name into the database.
	if (currentUser.IsEmergencyAdmin || (AllService.LdapService != nil && AllService.LdapService.IsEmergencyLocalAdminAccount(currentUser))) &&
		u.Username != currentUser.Username {
		return errors.New("Emergency local administrator usernames are reserved and cannot be changed")
	}
	if u.Status != 0 && !validAccountStatus(u.Status) {
		return errors.New("Invalid account status")
	}
	// Issue #30 finding 11: the check and the modification run in one
	// transaction against the committed database state, based on enabled
	// administrators only. A nil IsAdmin means "no change" (GORM struct
	// updates ignore zero values) and is not mistaken for a demotion.
	return DB.Transaction(func(tx *gorm.DB) error {
		current := &model.User{}
		if err := tx.First(current, u.Id).Error; err != nil {
			return err
		}
		currentEnabledAdmin := current.IsAdmin != nil && *current.IsAdmin && current.Status == model.COMMON_STATUS_ENABLE
		demoting := u.IsAdmin != nil && !*u.IsAdmin
		disabling := u.Status == model.COMMON_STATUS_DISABLED
		if currentEnabledAdmin && (demoting || disabling) {
			adminIDs, err := lockedEnabledAdminIDs(tx)
			if err != nil {
				return err
			}
			if otherEnabledAdmins(adminIDs, current.Id) == 0 {
				return errors.New("The last admin user cannot be disabled or demoted")
			}
		}
		return tx.Model(u).Updates(u).Error
	})
}

// FlushToken 清空token
func (us *UserService) FlushToken(u *model.User) error {
	return DB.Where("user_id = ?", u.Id).Delete(&model.UserToken{}).Error
}

// FlushTokenByUuid 清空token
func (us *UserService) FlushTokenByUuid(uuid string) error {
	return DB.Where("device_uuid = ?", uuid).Delete(&model.UserToken{}).Error
}

// FlushTokenByUuids 清空token
func (us *UserService) FlushTokenByUuids(uuids []string) error {
	return DB.Where("device_uuid in (?)", uuids).Delete(&model.UserToken{}).Error
}

// UpdatePassword 更新密码
func (us *UserService) UpdatePassword(u *model.User, password string) error {
	var err error
	u.Password, err = utils.EncryptPassword(password)
	if err != nil {
		return err
	}
	err = DB.Model(u).Update("password", u.Password).Error
	if err != nil {
		return err
	}
	err = us.FlushToken(u)
	return err
}

// IsAdmin 是否管理员
func (us *UserService) IsAdmin(u *model.User) bool {
	return u != nil && u.IsAdmin != nil && *u.IsAdmin
}

// RouteNames
func (us *UserService) RouteNames(u *model.User) []string {
	if us.IsAdmin(u) {
		return model.AdminRouteNames
	}
	return model.UserRouteNames
}

// InfoByOauthId 根据oauth的name和openId取用户信息
func (us *UserService) InfoByOauthId(op string, openId string) *model.User {
	ut := AllService.OauthService.UserThirdInfo(op, openId)
	if ut.Id == 0 {
		return nil
	}
	u := us.InfoById(ut.UserId)
	if u.Id == 0 || u.IsEmergencyAdmin || (AllService.LdapService != nil && AllService.LdapService.IsEmergencyLocalAdminAccount(u)) {
		return nil
	}
	return u
}

// RegisterByOauth 注册
func (us *UserService) RegisterByOauth(oauthUser *model.OauthUser, op string) (error, *model.User) {
	Lock.Lock("registerByOauth")
	defer Lock.UnLock("registerByOauth")
	ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId)
	if ut.Id != 0 {
		existing := us.InfoById(ut.UserId)
		if existing.Id > 0 && (existing.IsEmergencyAdmin || (AllService.LdapService != nil && AllService.LdapService.IsEmergencyLocalAdminAccount(existing))) {
			return ErrEmergencyAdminOAuthBinding, nil
		}
		return nil, existing
	}
	err, oauthType := AllService.OauthService.GetTypeByOp(op)
	if err != nil {
		return err, nil
	}
	//check if this email has been registered
	email := oauthUser.Email
	// only email is not empty
	if email != "" {
		email = strings.ToLower(email)
		// update email to oauthUser, in case it contain upper case
		oauthUser.Email = email
	}
	// Issue #30 finding 04: an unverified provider email cannot establish
	// ownership of an existing account. Auto-linking is restricted to
	// provider-verified emails; unverified identities fall through to fresh
	// registration instead of inheriting a local account.
	if email != "" && oauthUser.VerifiedEmail {
		// call this, if find user by email, it will update the email to local database
		user, ldapErr := AllService.LdapService.GetUserInfoByEmailLocal(email)
		// If we enable ldap, and the error is not ErrLdapUserNotFound, return the error because we could not sure if the user is not found in ldap
		if !(errors.Is(ldapErr, ErrLdapNotEnabled) || errors.Is(ldapErr, ErrLdapUserNotFound) || ldapErr == nil) {
			return ldapErr, user
		}
		if user.Id == 0 {
			// this means the user is not found in ldap, maybe ldao is not enabled
			user = us.InfoByEmail(email)
		}
		if user.Id != 0 {
			if user.IsEmergencyAdmin || (AllService.LdapService != nil && AllService.LdapService.IsEmergencyLocalAdminAccount(user)) {
				return ErrEmergencyAdminOAuthBinding, user
			}
			// Issue #30 finding 04: align with the LDAP authorization boundary —
			// an OAuth identity must never silently inherit a directory-managed
			// account, whose authorization is owned by the directory.
			if user.AuthSource == model.AuthSourceLDAP {
				return ErrOauthLDAPAutoLinkRestricted, user
			}
			// Issue #30 finding 04: administrator accounts require an explicit
			// bind by an authenticated administrator; auto-linking would let any
			// IdP account presenting a matching verified email gain admin access.
			if us.IsAdmin(user) {
				return ErrOauthAdminAutoLinkRestricted, user
			}
			ut.FromOauthUser(user.Id, oauthUser, oauthType, op)
			// Issue #30 finding 14: a failed link write must fail the
			// registration instead of reporting success without a binding.
			if err := DB.Create(ut).Error; err != nil {
				return err, user
			}
			return nil, user
		}
	}

	// Compute the unique username before opening the transaction: the lookup
	// queries the database and must not compete with the open transaction for
	// pooled connections.
	username := us.formatUsername(oauthUser.Username)
	usernameUnique := us.GenerateUsernameByOauth(username)
	ut = &model.UserThird{}
	ut.FromOauthUser(0, oauthUser, oauthType, op)
	user := &model.User{
		Username:   usernameUnique,
		GroupId:    1,
		AuthSource: model.AuthSourceOAuth,
	}
	oauthUser.ToUser(user, false)
	// Issue #30 finding 14: the account and its OAuth binding are created in
	// one transaction with error propagation; a partial registration (user
	// without binding, or a swallowed commit failure) is never reported as
	// success.
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(user).Error; err != nil {
			return err
		}
		if user.Id == 0 {
			return errors.New("OauthRegisterFailed")
		}
		ut.UserId = user.Id
		return tx.Create(ut).Error
	}); err != nil {
		return err, user
	}
	return nil, user
}

// GenerateUsernameByOauth 生成用户名
func (us *UserService) GenerateUsernameByOauth(name string) string {
	for us.IsUsernameExists(name) {
		name += strconv.Itoa(rand.Intn(10)) // Append a random digit (0-9)
	}
	return name
}

// UserThirdsByUserId
func (us *UserService) UserThirdsByUserId(userId uint) (res []*model.UserThird) {
	DB.Where("user_id = ?", userId).Find(&res)
	return res
}

func (us *UserService) UserThirdInfo(userId uint, op string) *model.UserThird {
	ut := &model.UserThird{}
	DB.Where("user_id = ? and op = ?", userId, op).First(ut)
	return ut
}

// IsPasswordEmptyById 根据用户id判断密码是否为空，主要用于第三方登录的自动注册
func (us *UserService) IsPasswordEmptyById(id uint) bool {
	u := &model.User{}
	if DB.Where("id = ?", id).First(u).Error != nil {
		return false
	}
	return u.Password == ""
}

// IsPasswordEmptyByUsername 根据用户id判断密码是否为空，主要用于第三方登录的自动注册
func (us *UserService) IsPasswordEmptyByUsername(username string) bool {
	u := &model.User{}
	if DB.Where("username = ?", username).First(u).Error != nil {
		return false
	}
	return u.Password == ""
}

// IsPasswordEmptyByUser 判断密码是否为空，主要用于第三方登录的自动注册
func (us *UserService) IsPasswordEmptyByUser(u *model.User) bool {
	return us.IsPasswordEmptyById(u.Id)
}

// Register 注册, 如果用户名已存在则返回nil
func (us *UserService) Register(username string, email string, password string, status model.StatusCode) *model.User {
	u := &model.User{
		Username: username,
		Email:    email,
		Password: password,
		GroupId:  1,
		Status:   status,
	}
	err := us.Create(u)
	if err != nil {
		return nil
	}
	return u
}

func (us *UserService) TokenList(page uint, size uint, f func(tx *gorm.DB)) *model.UserTokenList {
	res := &model.UserTokenList{}
	res.Page = int64(page)
	res.PageSize = int64(size)
	tx := DB.Model(&model.UserToken{})
	if f != nil {
		f(tx)
	}
	tx.Count(&res.Total)
	var tokens []model.UserToken
	tx.Scopes(Paginate(page, size)).Find(&tokens)
	// Issue #30 finding 06: management APIs never serialize the full session
	// credential; project each row onto the masked DTO.
	for i := range tokens {
		res.UserTokens = append(res.UserTokens, model.NewUserTokenDTO(&tokens[i]))
	}
	return res
}

func (us *UserService) TokenInfoById(id uint) *model.UserToken {
	ut := &model.UserToken{}
	DB.Where("id = ?", id).First(ut)
	return ut
}

func (us *UserService) DeleteToken(l *model.UserToken) error {
	return DB.Delete(l).Error
}

// Helper functions, used for formatting username
func (us *UserService) formatUsername(username string) string {
	username = strings.ReplaceAll(username, " ", "")
	username = strings.ToLower(username)
	return username
}

// Helper functions, getUserCount
func (us *UserService) getUserCount() int64 {
	var count int64
	DB.Model(&model.User{}).Count(&count)
	return count
}

// UserTokenExpireTimestamp 生成用户token过期时间
func (us *UserService) UserTokenExpireTimestamp() int64 {
	// Issue #30 finding 16: the database session expiry and the JWT signature
	// expiry share one source of truth (Config.SessionExpiry), so they can no
	// longer diverge into "database says alive, signature says expired".
	return time.Now().Add(Config.SessionExpiry()).Unix()
}

func (us *UserService) RefreshAccessToken(ut *model.UserToken) {
	newExp := time.Now().Add(Config.SessionExpiry()).Unix()
	// Issue #30 finding 16: a JWT signature carries a fixed expiry set at
	// signing time. Cap the refreshed database session at that upper bound so
	// the database never reports a session alive while the signature rejects
	// the same token. Opaque tokens (no JWT key configured) have no signature
	// bound and keep the full sliding window.
	if Jwt != nil && len(Jwt.Key) > 0 {
		if exp, ok := Jwt.Expiry(ut.Token); ok && exp.Unix() < newExp {
			newExp = exp.Unix()
		}
	}
	ut.ExpiredAt = newExp
	// Issue #30 finding 14: surface failed session-extension writes instead
	// of silently leaving the token with its old expiry.
	if err := DB.Model(ut).Update("expired_at", ut.ExpiredAt).Error; err != nil {
		if Logger != nil {
			Logger.WithError(err).Warn("failed to extend session expiration")
		}
	}
}

func (us *UserService) AutoRefreshAccessToken(ut *model.UserToken) {
	// Issue #30 finding 16: the refresh threshold uses the same unified
	// session expiry as the refresh itself.
	if ut.ExpiredAt-time.Now().Unix() < Config.SessionExpiry().Milliseconds()/3000 {
		us.RefreshAccessToken(ut)
	}
}

func (us *UserService) BatchDeleteUserToken(ids []uint) error {
	return DB.Where("id in ?", ids).Delete(&model.UserToken{}).Error
}

func (us *UserService) VerifyJWT(token string) (uint, error) {
	return Jwt.ParseToken(token)
}

// IsUsernameExists 判断用户名是否存在, it will check the internal database and LDAP(if enabled)
func (us *UserService) IsUsernameExists(username string) bool {
	if AllService != nil && AllService.LdapService != nil && AllService.LdapService.IsEmergencyLocalAdminUsername(username) {
		return true
	}
	return us.IsUsernameExistsLocal(username) || AllService.LdapService.IsUsernameExists(username)
}

func (us *UserService) IsUsernameExistsLocal(username string) bool {
	u := &model.User{}
	DB.Where("username = ?", username).First(u)
	return u.Id != 0
}

func (us *UserService) IsEmailExistsLdap(email string) bool {
	return AllService.LdapService.IsEmailExists(email)
}
