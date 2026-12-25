package main

import (
	"bufio"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http"
	"github.com/lejianwen/rustdesk-api/v2/lib/cache"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/lib/lock"
	"github.com/lejianwen/rustdesk-api/v2/lib/logger"
	"github.com/lejianwen/rustdesk-api/v2/lib/orm"
	"github.com/lejianwen/rustdesk-api/v2/lib/upload"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/spf13/cobra"
	"gorm.io/gorm"
)

// DatabaseVersion aliases the shared schema requirement in the model package
// so the API health endpoint can validate databases against the version this
// binary requires (Issue #30 re-review P2-5).
const DatabaseVersion = model.DatabaseVersion
const ldapSessionSourceVersion = 270
const emergencyAdminIsolationVersion = 272
const ldapAdminSourceVersion = 273
const initializationMarkerVersion = 274
const deviceReleasePolicyVersion = 269
const peersUniqueIndexVersion = 266

// @title 管理系统API
// @version 1.0
// @description 接口
// @basePath /api
// @securityDefinitions.apikey token
// @in header
// @name api-token
// @securitydefinitions.apikey BearerAuth
// @in header
// @name Authorization

var rootCmd = &cobra.Command{
	Use:   "apimain",
	Short: "RUSTDESK API SERVER",
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		InitGlobal()
	},
	Run: func(cmd *cobra.Command, args []string) {
		global.Logger.Info("API SERVER START")
		// Start only after schema initialization; CLI commands do not start a worker.
		go service.AllService.LdapService.RunSessionReconciliation(cmd.Context())
		http.ApiInit()
	},
}

var resetPwdCmd = &cobra.Command{
	Use:     "reset-admin-pwd [pwd|-]",
	Example: "reset-admin-pwd -   (reads the password from stdin, keeping it out of shell history and the process list)",
	Short:   "Reset Admin Password",
	Args:    cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		// Issue #30 finding 26: a bare argument lands in shell history and
		// the process list; "-" (or no argument) reads the password from
		// stdin instead.
		pwd := ""
		if len(args) == 1 && args[0] != "" && args[0] != "-" {
			pwd = args[0]
		} else {
			line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
			if err != nil && line == "" {
				global.Logger.Error("failed to read password from stdin: ", err)
				return
			}
			pwd = strings.TrimSpace(line)
		}
		if pwd == "" {
			global.Logger.Error("password must not be empty")
			return
		}
		admin := service.AllService.UserService.InfoById(1)
		if admin.Id == 0 {
			global.Logger.Warn("user not found! ")
			return
		}
		err := service.AllService.UserService.UpdatePassword(admin, pwd)
		if err != nil {
			global.Logger.Error("reset password fail! ", err)
			return
		}
		global.Logger.Info("reset password success! ")
	},
}
var resetUserPwdCmd = &cobra.Command{
	Use:     "reset-pwd [userId] [pwd]",
	Example: "reset-pwd 2 123456",
	Short:   "Reset User Password",
	Args:    cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		userId := args[0]
		pwd := args[1]
		uid, err := strconv.Atoi(userId)
		if err != nil {
			global.Logger.Warn("userId must be int!")
			return
		}
		if uid <= 0 {
			global.Logger.Warn("userId must be greater than 0! ")
			return
		}
		u := service.AllService.UserService.InfoById(uint(uid))
		if u.Id == 0 {
			global.Logger.Warn("user not found! ")
			return
		}
		err = service.AllService.UserService.UpdatePassword(u, pwd)
		if err != nil {
			global.Logger.Warn("reset password fail! ", err)
			return
		}
		global.Logger.Info("reset password success!")
	},
}

// Explicit offline operator classification is required for a historical
// account whose authentication source cannot be inferred safely.
var classifyLegacyAccountCmd = &cobra.Command{
	Use:   "classify-legacy-account [userId] [local|oauth]",
	Short: "Classify a verified legacy account (operator only)",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil || id == 0 {
			return fmt.Errorf("invalid user ID")
		}
		source := args[1]
		if source != model.AuthSourceLocal && source != model.AuthSourceOAuth {
			return fmt.Errorf("source must be local or oauth")
		}
		return global.DB.Transaction(func(tx *gorm.DB) error {
			var user model.User
			if err := tx.First(&user, id).Error; err != nil {
				return err
			}
			if user.AuthSource != "" {
				return fmt.Errorf("account already has an authentication source")
			}
			if source == model.AuthSourceLocal && user.Password == "" {
				return fmt.Errorf("local account has no password")
			}
			if source == model.AuthSourceOAuth {
				var links int64
				if err := tx.Model(&model.UserThird{}).Where("user_id = ?", id).Count(&links).Error; err != nil {
					return err
				}
				if links == 0 {
					return fmt.Errorf("account has no OAuth binding")
				}
			}
			result := tx.Model(&model.User{}).Where("id = ? AND auth_source = ?", id, "").Update("auth_source", source)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return fmt.Errorf("account changed concurrently")
			}
			return tx.Where("user_id = ?", id).Delete(&model.UserToken{}).Error
		})
	},
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&global.ConfigPath, "config", "c", "./conf/config.yaml", "choose config file")
	rootCmd.AddCommand(resetPwdCmd, resetUserPwdCmd, classifyLegacyAccountCmd)
}
func main() {
	if err := rootCmd.Execute(); err != nil {
		global.Logger.Error(err)
		os.Exit(1)
	}
}

func InitGlobal() {
	//配置解析
	global.Viper = config.Init(&global.Config, global.ConfigPath)

	//日志
	global.Logger = logger.New(&logger.Config{
		Path:         global.Config.Logger.Path,
		Level:        global.Config.Logger.Level,
		ReportCaller: global.Config.Logger.ReportCaller,
	})

	global.InitI18n()

	//redis
	global.Redis = redis.NewClient(&redis.Options{
		Addr:     global.Config.Redis.Addr,
		Password: global.Config.Redis.Password,
		DB:       global.Config.Redis.Db,
	})

	//cache
	if global.Config.Cache.Type == cache.TypeFile {
		fc := cache.NewFileCache()
		fc.SetDir(global.Config.Cache.FileDir)
		global.Cache = fc
	} else if global.Config.Cache.Type == cache.TypeRedis {
		global.Cache = cache.NewRedis(&redis.Options{
			Addr:     global.Config.Cache.RedisAddr,
			Password: global.Config.Cache.RedisPwd,
			DB:       global.Config.Cache.RedisDb,
		})
	}
	//gorm
	if global.Config.Gorm.Type == config.TypeMysql {

		dsn := fmt.Sprintf("%s:%s@(%s)/%s?charset=utf8mb4&parseTime=True&loc=Local&tls=%s",
			global.Config.Mysql.Username,
			global.Config.Mysql.Password,
			global.Config.Mysql.Addr,
			global.Config.Mysql.Dbname,
			global.Config.Mysql.Tls,
		)

		global.DB = orm.NewMysql(&orm.MysqlConfig{
			Dsn:          dsn,
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	} else if global.Config.Gorm.Type == config.TypePostgresql {
		dsn := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s TimeZone=%s",
			global.Config.Postgresql.Host,
			global.Config.Postgresql.Port,
			global.Config.Postgresql.User,
			global.Config.Postgresql.Password,
			global.Config.Postgresql.Dbname,
			global.Config.Postgresql.Sslmode,
			global.Config.Postgresql.TimeZone,
		)
		global.DB = orm.NewPostgresql(&orm.PostgresqlConfig{
			Dsn:          dsn,
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	} else {
		//sqlite
		global.DB = orm.NewSqlite(&orm.SqliteConfig{
			MaxIdleConns: global.Config.Gorm.MaxIdleConns,
			MaxOpenConns: global.Config.Gorm.MaxOpenConns,
		}, global.Logger)
	}

	//validator
	global.ApiInitValidator()

	//oss
	global.Oss = &upload.Oss{
		AccessKeyId:     global.Config.Oss.AccessKeyId,
		AccessKeySecret: global.Config.Oss.AccessKeySecret,
		Host:            global.Config.Oss.Host,
		CallbackUrl:     global.Config.Oss.CallbackUrl,
		ExpireTime:      global.Config.Oss.ExpireTime,
		MaxByte:         global.Config.Oss.MaxByte,
	}

	//jwt
	//fmt.Println(global.Config.Jwt.PrivateKey)
	// Issue #30 finding 16: the JWT signature expiry and the database session
	// expiry share one source of truth (Config.SessionExpiry, driven by
	// app.token-expire). A stale, explicitly different jwt.expire-duration is
	// warned about and ignored.
	if global.Config.Jwt.ExpireDuration != 0 &&
		global.Config.App.TokenExpire != 0 &&
		global.Config.Jwt.ExpireDuration != global.Config.App.TokenExpire {
		global.Logger.Warn("jwt.expire-duration differs from app.token-expire; using app.token-expire for both the JWT signature and database sessions")
	}
	global.Jwt = jwt.NewJwt(global.Config.Jwt.Key, global.Config.SessionExpiry())
	//locker
	global.Lock = lock.NewLocal()

	//service
	service.New(&global.Config, global.DB, global.Logger, global.Jwt, global.Lock)

	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{
		CaptchaThreshold:      global.Config.App.CaptchaThreshold,
		BanThreshold:          global.Config.App.BanThreshold,
		AccountFailThreshold:  global.Config.App.AccountFailThreshold,
		AccountBanDuration:    global.Config.App.AccountBanDuration,
		LoginRequestsPerIP:    global.Config.App.LoginRequestsPerIP,
		UsernameFailThreshold: global.Config.App.UsernameFailThreshold,
		AuthConcurrency:       global.Config.App.AuthConcurrency,
		AttemptsWindow:        10 * time.Minute,
		BanDuration:           30 * time.Minute,
	})
	global.LoginLimiter.RegisterProvider(utils.B64StringCaptchaProvider{})

	// 匿名遥测端点（sysinfo/audit）限流器
	global.RateLimiter = utils.NewRateLimiter()
	global.DeviceRateLimiter = utils.NewRateLimiter()
	// Migration failures must stop startup: the version transactions invalidate
	// pre-upgrade sessions and record the schema version, and serving traffic
	// against a half-migrated schema could issue unrevoked legacy sessions.
	if err := DatabaseAutoUpdate(); err != nil {
		global.Logger.Fatalf("database migration failed: %v", err)
	}
	if err := service.SyncEmergencyAdminAccounts(); err != nil {
		global.Logger.Fatalf("sync emergency administrator accounts failed: %v", err)
	}
}

func DatabaseAutoUpdate() error {
	version := DatabaseVersion

	db := global.DB

	if global.Config.Gorm.Type == config.TypeMysql {
		//检查存不存在数据库，不存在则创建
		dbName := db.Migrator().CurrentDatabase()
		if dbName == "" {
			dbName = global.Config.Mysql.Dbname
			// 移除 DSN 中的数据库名称，以便初始连接时不指定数据库
			dsnWithoutDB := fmt.Sprintf("%s:%s@(%s)/%s?charset=utf8mb4&parseTime=True&loc=Local",
				global.Config.Mysql.Username,
				global.Config.Mysql.Password,
				global.Config.Mysql.Addr,
				"",
			)

			//新链接
			dbWithoutDB := orm.NewMysql(&orm.MysqlConfig{
				Dsn: dsnWithoutDB,
			}, global.Logger)
			// 获取底层的 *sql.DB 对象，并确保在程序退出时关闭连接
			sqlDBWithoutDB, err := dbWithoutDB.DB()
			if err != nil {
				return fmt.Errorf("open mysql helper connection: %w", err)
			}
			defer func() {
				if err := sqlDBWithoutDB.Close(); err != nil {
					global.Logger.Errorf("关闭连接失败: %v", err)
				}
			}()

			err = dbWithoutDB.Exec("CREATE DATABASE IF NOT EXISTS " + dbName + " DEFAULT CHARSET utf8mb4").Error
			if err != nil {
				return fmt.Errorf("create mysql database: %w", err)
			}
		}
	}

	if !db.Migrator().HasTable(&model.Version{}) {
		// Issue #30 re-review P1-8: do not return directly — fall through so
		// ensureInitialAdmin runs on the fresh-install path too.
		if err := Migrate(uint(version)); err != nil {
			return err
		}
	} else {
		//查找最后一个version
		var v model.Version
		// Issue #30 re-review 3d77c1f8 #13: 区分"版本表为空"（全新/未记录版本的
		// 库，按 version=0 继续迁移）与"读取失败"（数据库错误，中止启动）。原代码
		// 未检查 db.Last 的错误——读取失败时 v 保持零值，可能被误判为"需要迁移"
		// 或静默跳过步骤。
		if err := db.Last(&v).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("read database version: %w", err)
			}
			// 版本表为空：v.Version 保持 0，按未迁移处理。
		}
		// Issue #30 re-review 3d77c1f8 #13: 245/246 历史数据迁移已移入 Migrate，
		// 在版本行提交**之前**执行并核验（错误向上传播、整体回滚、保持旧版本、
		// 下次启动重试），不再在此处运行。
		if v.Version < uint(version) {
			if err := Migrate(uint(version)); err != nil {
				return err
			}
		}
	}
	// Issue #30 re-review d2d12332 P1-4: read-only residue check — runs on every
	// startup (including databases that skip Migrate because they are already at
	// the migrated version), so a database mislabeled by the old bug is flagged
	// for controlled repair instead of silently keeping pre-245 format rows.
	logLegacyFormatResidueWarning(db)
	// Issue #30 re-review P1-8: initial admin creation runs on EVERY startup
	// (idempotent, keyed on the absence of the "admin" account), so a restart
	// after a failed first-run credential/admin write re-creates the admin
	// instead of leaving the deployment without one. Migrate is skipped on
	// restart once the version is recorded, which is exactly the gap this
	// closes.
	if err := ensureInitialAdmin(); err != nil {
		return err
	}
	return nil
}

// initialAdminCredentialsFileName is the one-time delivery file for the
// initial admin credentials (Issue #30 finding 26). It is created with 0600
// permissions on the very first run only; the operator must delete it after
// changing the password, and startup logs nag while it still exists. It is a
// var (not const) so migration tests can redirect it into a temp directory and
// never write plaintext credentials into the source tree (re-review P1-1).
var initialAdminCredentialsFileName = "initial-admin-credentials.txt"

// deliverInitialAdminCredentials writes the one-time initial admin
// credentials to a 0600 file (Issue #30 finding 26). The plaintext password
// is never written to the persistent log.
func deliverInitialAdminCredentials(path, username, password string) error {
	content := fmt.Sprintf(
		"RustDesk API — initial admin credentials (one-time)\n"+
			"username: %s\n"+
			"password: %s\n\n"+
			"Change this password after the first login, then delete this file.\n",
		username, password,
	)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return err
	}
	// os.WriteFile only applies perm when the file is created; when an existing
	// (possibly broader-permission) file is overwritten the mode is untouched.
	// Re-review P1-1: always tighten to 0600 so a pre-existing wider mode can
	// never retain plaintext credentials.
	return os.Chmod(path, 0600)
}

// legacyOAuthTypeMigration performs the pre-245 historical data migration:
// sync oauths.oauth_type from op, backfill the google issuer, sync
// user_thirds.oauth_type/op from third_type, and migrate legacy google
// authorizations into the user email. Issue #30 re-review 3d77c1f8 #13: every
// step checks and propagates its error, so a failed historical migration aborts
// the whole version transaction — the schema version is not recorded, the
// database stays on its old version, and the next startup retries.
func legacyOAuthTypeMigration(db *gorm.DB) error {
	// Issue #30 re-review d2d12332 P1-4: only backfill rows that are provably
	// in the pre-245 format — the new column empty/NULL while the legacy column
	// is set. Current-format rows already carry oauth_type/op (and the废弃的
	// third_type is empty), so an unconditional `set oauth_type = third_type`
	// would blank out their valid fields on a database whose version row is
	// missing or was mislabeled. Scoping the UPDATE makes the migration safe for
	// blank new databases, explicit historical databases, and databases with
	// business data but an unknown version alike.
	if err := db.Exec("update oauths set oauth_type = op where (oauth_type = '' or oauth_type is null) and op != ''").Error; err != nil {
		return err
	}
	if err := db.Exec("update oauths set issuer = 'https://accounts.google.com' where op = 'google' and (issuer is null or issuer = '')").Error; err != nil {
		return err
	}
	// Issue #30 re-review bc961bc6 P1-1 (mixed-data hardening): backfill
	// users.email for the LEGACY Google email-flow bindings ONLY, and do it before
	// the user_thirds oauth_type/op backfill below so a row is still identifiable
	// as pre-245 (oauth_type empty while third_type='google'). Selecting by
	// third_type='google' alone would also catch hybrid rows that already carry the
	// new fields but kept the deprecated third_type: their OpenId is an OIDC sub
	// (not an email) and would clobber the user's email. Require oauth_type empty
	// (unambiguously old format), fill the email only while still empty, and skip
	// + report hybrid rows instead of guessing.
	uts := make([]model.UserThird, 0)
	if err := db.Where("third_type = ? AND (oauth_type = '' OR oauth_type IS NULL)", "google").Find(&uts).Error; err != nil {
		return err
	}
	// Issue #30 re-review 564f41f3 P1-2: only backfill records CONFIRMED to be the
	// legacy Google email flow AND whose OpenId is a valid email. A custom-IdP op
	// is not the legacy flow; an OIDC sub (e.g. "subject-3") is not an email and
	// must never land in users.email. Such rows, and users with more than one
	// candidate, are left untouched + reported for manual review instead of guessed.
	candidatesByUser := make(map[uint][]string)
	for _, ut := range uts {
		if ut.UserId <= 0 || ut.OpenId == "" {
			continue
		}
		if ut.Op != "" && ut.Op != "google" {
			global.Logger.Warnf("user_thirds row for user %d has op=%q (not the legacy google email flow); email left untouched, review manually", ut.UserId, ut.Op)
			continue
		}
		addr, err := mail.ParseAddress(ut.OpenId)
		if err != nil {
			global.Logger.Warnf("user_thirds row for user %d has a non-email OpenId; email left untouched, review manually", ut.UserId)
			continue
		}
		// Issue #30 re-review 74288a16: store the PARSED bare email, not the raw
		// OpenId. ParseAddress accepts display-name forms ("Name <a@b.c>"); only a
		// bare address is ever written to users.email, so any display name is stripped.
		candidatesByUser[ut.UserId] = append(candidatesByUser[ut.UserId], addr.Address)
	}
	for userId, emails := range candidatesByUser {
		if len(emails) > 1 {
			global.Logger.Warnf("user %d has %d candidate legacy-google emails; email left untouched, review manually", userId, len(emails))
			continue
		}
		if err := db.Model(&model.User{}).
			Where("id = ? AND (email = '' or email is null)", userId).
			Update("email", emails[0]).Error; err != nil {
			return err
		}
	}

	var hybridUserThirds int64
	if err := db.Raw("select count(*) from user_thirds where third_type = 'google' and oauth_type is not null and oauth_type != ''").Scan(&hybridUserThirds).Error; err != nil {
		global.Logger.Warnf("legacy google hybrid-binding check skipped: %v", err)
	} else if hybridUserThirds > 0 {
		global.Logger.Warnf("skipped %d user_thirds row(s) keeping third_type='google' while already carrying oauth_type; their OpenId is not treated as an email source, review manually instead of backfilling the user email", hybridUserThirds)
	}
	// Issue #30 re-review bc961bc6 P1-1: fill oauth_type and op SEPARATELY, each
	// only while empty. The previous combined update overwrote an already-set op
	// (e.g. a custom IdP op) with third_type, breaking binding lookups that rely
	// on the original op.
	if err := db.Exec("update user_thirds set oauth_type = third_type where (oauth_type = '' or oauth_type is null) and third_type != ''").Error; err != nil {
		return err
	}
	if err := db.Exec("update user_thirds set op = third_type where (op = '' or op is null) and third_type != ''").Error; err != nil {
		return err
	}
	return nil
}

// legacyGoogleIssuerMigration performs the pre-246 historical backfill of the
// google OAuth issuer for rows that still have a null issuer. Issue #30
// re-review 3d77c1f8 #13: error propagated so a failure aborts the migration.
func legacyGoogleIssuerMigration(db *gorm.DB) error {
	return db.Exec("update oauths set issuer = 'https://accounts.google.com' where op = 'google' and (issuer is null or issuer = '')").Error
}

// logLegacyFormatResidueWarning performs a READ-ONLY check for databases that
// are at (or above) the migrated version yet still hold pre-245 format rows —
// the signature of a database mislabeled by the old bug (the version was
// recorded before the 245/246 data migrations completed, so startup now skips
// them). It never mutates data; it logs guidance so an operator reviews those
// rows and runs a controlled repair instead of a blind full-table re-run.
// Issue #30 re-review d2d12332 P1-4.
func logLegacyFormatResidueWarning(db *gorm.DB) {
	var staleUserThirds, staleOauths int64
	if err := db.Raw(
		"select count(*) from user_thirds where (oauth_type = '' or oauth_type is null) and third_type != ''",
	).Scan(&staleUserThirds).Error; err != nil {
		global.Logger.Warnf("legacy-format residue check (user_thirds) skipped: %v", err)
		return
	}
	if err := db.Raw(
		"select count(*) from oauths where (oauth_type = '' or oauth_type is null) and op != ''",
	).Scan(&staleOauths).Error; err != nil {
		global.Logger.Warnf("legacy-format residue check (oauths) skipped: %v", err)
		return
	}
	if staleUserThirds > 0 || staleOauths > 0 {
		global.Logger.Warnf(
			"database is at a migrated version but still holds pre-245 format rows "+
				"(user_thirds=%d, oauths=%d); it may have been mislabeled by an older "+
				"bug. Review those rows and run a controlled repair rather than a "+
				"blind full-table migration.",
			staleUserThirds, staleOauths,
		)
	}
}

func Migrate(version uint) error {
	global.Logger.Info("Migrating....", version)
	// Issue #30 finding 26: nag while the one-time initial-admin credentials
	// file still exists, so plaintext credentials are not retained
	// indefinitely. The file is created only on the very first run.
	if _, statErr := os.Stat(initialAdminCredentialsFileName); statErr == nil {
		global.Logger.Warn("the initial admin credentials file " + initialAdminCredentialsFileName + " still exists; retrieve it if unused, and delete it after the admin password has been changed")
	}
	err := global.DB.AutoMigrate(
		&model.Version{},
		&model.InitializationMarker{},
		&model.User{},
		&model.UserToken{},
		&model.EmergencyAuthAudit{},
		&model.Tag{},
		&model.AddressBook{},
		&model.Peer{},
		&model.Group{},
		&model.UserThird{},
		&model.Oauth{},
		&model.LoginLog{},
		&model.ShareRecord{},
		&model.AuditConn{},
		&model.AuditFile{},
		&model.PeerOwnershipAudit{},
		&model.AddressBookCollection{},
		&model.AddressBookCollectionRule{},
		&model.ServerCmd{},
		&model.DeviceGroup{},
	)
	if err != nil {
		return fmt.Errorf("auto migrate: %w", err)
	}
	// Record the version only after the device ID constraint is verified.
	if version >= peersUniqueIndexVersion && !ensurePeersIdUniqueIndex() {
		return fmt.Errorf("peers.id unique index verification failed; repair the data and restart to retry migration")
	}
	// Issue #30 re-review d2d12332 #13/35: the schema DDL above (AutoMigrate)
	// and the index verification run OUTSIDE the data transaction below. If a
	// data migration fails, this transaction rolls back the data changes and the
	// version row (so the next startup retries), but the already-applied DDL is
	// NOT rolled back — do not claim every DDL statement is transactional.
	if err := global.DB.Transaction(func(tx *gorm.DB) error {
		if version >= deviceReleasePolicyVersion {
			if err := migrateDeviceReleasePolicy(tx); err != nil {
				return fmt.Errorf("migrate device release policy: %w", err)
			}
		}
		if version >= ldapSessionSourceVersion {
			var previous int64
			if err := tx.Model(&model.Version{}).Where("version >= ?", ldapSessionSourceVersion).Count(&previous).Error; err != nil {
				return err
			}
			// Historical accounts have no reliable source marker. Invalidate
			// pre-upgrade sessions once; require fresh authentication.
			if previous == 0 {
				if err := tx.Where("1 = 1").Delete(&model.UserToken{}).Error; err != nil {
					return err
				}
			}
		}
		if version >= emergencyAdminIsolationVersion {
			var previous int64
			if err := tx.Model(&model.Version{}).Where("version >= ?", emergencyAdminIsolationVersion).Count(&previous).Error; err != nil {
				return err
			}
			// The previous broad emergency fallback may have issued local
			// sessions before the explicit allowlist/marker existed. Invalidate
			// every existing session once so no pre-isolation token survives.
			if previous == 0 {
				if err := tx.Where("1 = 1").Delete(&model.UserToken{}).Error; err != nil {
					return err
				}
			}
		}
		if version >= ldapAdminSourceVersion {
			var previous int64
			if err := tx.Model(&model.Version{}).Where("version >= ?", ldapAdminSourceVersion).Count(&previous).Error; err != nil {
				return err
			}
			// Backfill the role-origin marker for existing LDAP-managed
			// administrators. If the admin group is later removed from the
			// configuration, session checks fail closed for these accounts
			// instead of keeping an unverifiable administrator role forever.
			if previous == 0 {
				if err := tx.Model(&model.User{}).
					Where("auth_source = ? AND is_admin = ?", model.AuthSourceLDAP, true).
					Update("ldap_admin_managed", true).Error; err != nil {
					return err
				}
			}
		}
		if version >= initializationMarkerVersion {
			var previous int64
			if err := tx.Model(&model.Version{}).Where("version >= ?", initializationMarkerVersion).Count(&previous).Error; err != nil {
				return err
			}
			if previous == 0 {
				// Issue #30 re-review 1e6504d0 P1-1: databases created before
				// the marker existed (version 273) already completed their
				// first-run initialization under the old code. Record the
				// marker for them during the upgrade — otherwise
				// ensureInitialAdmin sees the missing marker and, when the
				// default admin account was later deleted or renamed,
				// re-creates an enabled local admin and rewrites its
				// credentials. A database with zero users is treated as
				// uninitialized so first-run provisioning (and its retryable
				// failure path) still runs.
				var users int64
				if err := tx.Model(&model.User{}).Count(&users).Error; err != nil {
					return err
				}
				if users > 0 {
					// Idempotent: a database that already carries the marker
					// (e.g. its version row was rolled back) must not fail the
					// upgrade on a primary-key conflict.
					var markers int64
					if err := tx.Model(&model.InitializationMarker{}).Count(&markers).Error; err != nil {
						return err
					}
					if markers == 0 {
						if err := tx.Create(&model.InitializationMarker{Id: 1}).Error; err != nil {
							return err
						}
					}
				}
			}
		}
		// Issue #30 re-review 3d77c1f8 #13: the historical 245/246 data
		// migrations run here — after AutoMigrate (the schema they touch is
		// ready) and BEFORE the version row is committed — with their errors
		// propagated. Previously the version was recorded by Migrate first and
		// 245/246 ran afterwards in DatabaseAutoUpdate with unchecked errors:
		// a failed historical step left the version advanced, so the next
		// startup skipped the incomplete step. Running them inside this
		// transaction means any failure rolls the whole migration back, keeps
		// the old version, and the next startup retries. Gated on the previous
		// version so they only run when upgrading from below 245/246.
		var prev model.Version
		prevErr := tx.Last(&prev).Error
		if prevErr != nil && !errors.Is(prevErr, gorm.ErrRecordNotFound) {
			return prevErr
		}
		prevVersion := uint(0)
		if prevErr == nil {
			prevVersion = prev.Version
		}
		if prevVersion < 245 {
			if err := legacyOAuthTypeMigration(tx); err != nil {
				return fmt.Errorf("version 245 migration: %w", err)
			}
		}
		if prevVersion < 246 {
			if err := legacyGoogleIssuerMigration(tx); err != nil {
				return fmt.Errorf("version 246 migration: %w", err)
			}
		}
		return tx.Create(&model.Version{Version: version}).Error
	}); err != nil {
		return fmt.Errorf("save database version: %w", err)
	}
	// Issue #30 re-review P1-8: initial admin/group creation moved out of
	// Migrate into ensureInitialAdmin (called by DatabaseAutoUpdate on every
	// startup), so a failed first-run write is safely retryable instead of
	// being skipped by the version-row-count gate.
	return nil

}

// ensureInitialAdmin creates the initial administrator exactly once and is
// safe to retry (Issue #30 re-review P1-8). The previous logic keyed initial
// creation on the version-row count (vc == 1) inside Migrate: if the version
// committed but the credential/admin write then failed, the Version table
// already existed, so DatabaseAutoUpdate skipped Migrate on restart
// (v.Version was no longer < version) and the deployment was left without any
// administrator. Keying on the actual absence of the "admin" account makes
// initialization idempotent and retryable: a restart after a failed write
// re-creates the admin, and an existing admin is never duplicated.
func ensureInitialAdmin() error {
	// Issue #30 re-review b3b7138e P1-D: gate on the persisted initialization
	// marker, not on the admin account's existence. Once first-run
	// initialization has completed, a restart must never recreate the default
	// admin (with freshly written credentials) even if an operator has since
	// removed or renamed it. The marker is recorded only after provisioning,
	// so a failed first run stays retryable.
	var markers int64
	if err := global.DB.Model(&model.InitializationMarker{}).Count(&markers).Error; err != nil {
		return fmt.Errorf("check initialization marker: %w", err)
	}
	if markers > 0 {
		return nil
	}
	var adminCount int64
	if err := global.DB.Model(&model.User{}).Where("username = ?", "admin").Count(&adminCount).Error; err != nil {
		return fmt.Errorf("check initial admin: %w", err)
	}
	if adminCount == 0 {
		if err := provisionInitialAdmin(); err != nil {
			return err
		}
	}
	// Record completion. This also covers the crash window between admin
	// creation and marker recording (admin exists, marker absent -> record it,
	// create nothing). If this write fails the marker stays absent and the
	// next startup retries safely.
	if err := global.DB.Create(&model.InitializationMarker{Id: 1}).Error; err != nil {
		return fmt.Errorf("record initialization marker: %w", err)
	}
	return nil
}

// provisionInitialAdmin creates the default groups, the initial admin account,
// and delivers its credentials. Called only when no initial admin exists and no
// initialization marker has been recorded (Issue #30 re-review b3b7138e P1-D).
func provisionInitialAdmin() error {
	localizer := global.Localizer("")
	defaultGroup, _ := localizer.LocalizeMessage(&i18n.Message{
		ID: "DefaultGroup",
	})
	if err := ensureGroup(defaultGroup, model.GroupTypeDefault); err != nil {
		return err
	}
	shareGroup, _ := localizer.LocalizeMessage(&i18n.Message{
		ID: "ShareGroup",
	})
	if err := ensureGroup(shareGroup, model.GroupTypeShare); err != nil {
		return err
	}
	isAdmin := true
	admin := &model.User{
		Username:   "admin",
		AuthSource: model.AuthSourceLocal,
		Nickname:   "Admin",
		Status:     model.COMMON_STATUS_ENABLE,
		IsAdmin:    &isAdmin,
		GroupId:    1,
	}
	// Issue #30 finding 26: a generation failure must never create an admin
	// with an empty password hash.
	pwd := utils.RandomString(20)
	if pwd == "" {
		return fmt.Errorf("failed to generate a secure initial admin password")
	}
	// The plaintext password is delivered via a 0600 file — never written to
	// the persistent log (Issue #30 finding 26).
	if err := deliverInitialAdminCredentials(initialAdminCredentialsFileName, admin.Username, pwd); err != nil {
		return fmt.Errorf("deliver initial admin credentials: %w", err)
	}
	global.Logger.Warn("initial admin credentials written to " + initialAdminCredentialsFileName + " (mode 0600) — retrieve them, change the password after the first login, then delete the file")
	var err error
	admin.Password, err = utils.EncryptPassword(pwd)
	if err != nil {
		// Issue #30 re-review P1-8: return (not Fatalf) so the failure is
		// retryable — a restart re-creates the admin instead of aborting here.
		return fmt.Errorf("generate admin password: %w", err)
	}
	if err := global.DB.Create(admin).Error; err != nil {
		return fmt.Errorf("create default admin: %w", err)
	}
	return nil
}

// ensureGroup creates a group only when one with the same name does not exist,
// so retrying initial initialization never duplicates groups (Issue #30
// re-review P1-8).
func ensureGroup(name string, groupType int) error {
	var count int64
	if err := global.DB.Model(&model.Group{}).Where("name = ?", name).Count(&count).Error; err != nil {
		return fmt.Errorf("check group %q: %w", name, err)
	}
	if count > 0 {
		return nil
	}
	group := &model.Group{
		Name: name,
		Type: groupType,
	}
	if err := service.AllService.GroupService.Create(group); err != nil {
		return fmt.Errorf("create group %q: %w", name, err)
	}
	return nil
}

// Backfill v268 releases by the exact device ID recorded in the audit. Only an
// unowned record with a latest successful release needs administrator assignment.
// A nil policy remains closed to self-claim until this transaction commits.
func migrateDeviceReleasePolicy(tx *gorm.DB) error {
	later := tx.Table("peer_ownership_audits AS later").Select("1").
		Where("later.device_id = released.device_id AND later.id > released.id AND later.result = ?", "success")
	released := tx.Table("peer_ownership_audits AS released").Select("1").
		Where("released.device_id = peers.id AND released.action = ? AND released.result = ?", "release", "success")
	if tx.Dialector.Name() == "mysql" {
		later = later.Where("CAST(later.device_id AS BINARY) = CAST(released.device_id AS BINARY)")
		released = released.Where("CAST(released.device_id AS BINARY) = CAST(peers.id AS BINARY)")
	}
	if err := tx.Model(&model.Peer{}).Where("user_id = 0 AND self_claim_allowed IS NULL").
		Where("EXISTS (?)", released.Where("NOT EXISTS (?)", later)).
		UpdateColumn("self_claim_allowed", false).Error; err != nil {
		return err
	}
	return tx.Model(&model.Peer{}).Where("self_claim_allowed IS NULL").UpdateColumn("self_claim_allowed", true).Error
}

// AutoMigrate can skip an existing index by name. Verify the actual constraint
// before recording the database version, so an operator can repair and retry.
func ensurePeersIdUniqueIndex() bool {
	var duplicates int64
	if err := global.DB.Raw(`SELECT COUNT(*) FROM (
		SELECT id FROM peers GROUP BY id HAVING COUNT(*) > 1
	) AS duplicate_ids`).Scan(&duplicates).Error; err != nil {
		global.Logger.WithError(err).Error("peers.id duplicate check failed")
		return false
	}
	if duplicates != 0 {
		global.Logger.WithField("duplicate_groups", duplicates).Error("resolve duplicate peers.id values and restart to retry migration")
		return false
	}

	const indexName = "idx_peers_id_unique"
	var matches int64
	var query string
	switch global.DB.Dialector.Name() {
	case "mysql":
		query = `SELECT COUNT(*) FROM information_schema.statistics
			WHERE table_schema = DATABASE() AND table_name = 'peers' AND index_name = ?
			HAVING COUNT(*) = 1 AND SUM(CASE WHEN non_unique = 0 AND column_name = 'id'
				AND sub_part IS NULL THEN 1 ELSE 0 END) = 1`
	case "postgres":
		query = `SELECT COUNT(*) FROM pg_index i
			JOIN pg_class ic ON ic.oid = i.indexrelid
			JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
			WHERE i.indrelid = to_regclass('peers') AND ic.relname = ?
				AND i.indisunique AND i.indisvalid AND i.indisready AND i.indislive
				AND i.indpred IS NULL AND i.indnatts = 1 AND a.attname = 'id'`
	case "sqlite":
		query = `SELECT COUNT(*) FROM pragma_index_list('peers') AS i
			JOIN pragma_index_xinfo(i.name) AS x ON x."key" = 1
			WHERE i.name = ? AND i."unique" = 1 AND i.partial = 0
			HAVING COUNT(*) = 1 AND SUM(CASE WHEN x.cid >= 0 AND x.name = 'id' THEN 1 ELSE 0 END) = 1`
	}
	if query != "" {
		if err := global.DB.Raw(query, indexName).Scan(&matches).Error; err != nil {
			global.Logger.WithError(err).Error("peers.id unique index check failed")
			return false
		}
	}
	if matches != 1 {
		global.Logger.WithField("index", indexName).Error("repair the peers.id unique index and restart to retry migration")
		return false
	}
	return true
}
