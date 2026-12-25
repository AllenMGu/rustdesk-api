package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// setupMigrateTestEnv 初始化 Migrate() 所需的全局依赖（in-memory sqlite、
// 静默日志、空 bundle localizer），测试结束恢复原值。
// dsn 必须每个测试唯一：cache=shared 的内存库在进程内按名字共享，
// 复用同名会导致测试间互相污染。
func setupMigrateTestEnv(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	return setupMigrationDatabase(t, sqlite.Open(dsn), config.TypeSqlite)
}

func setupMigrationDatabase(t *testing.T, dialector gorm.Dialector, dbType string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(dialector, &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open %s: %v", dbType, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	prevDB, prevConfig, prevLogger, prevLocalizer := global.DB, global.Config, global.Logger, global.Localizer
	prevServiceDB, prevAllService, prevServiceLogger := service.DB, service.AllService, service.Logger
	// Re-review P1-1: redirect the one-time credentials file into a temp dir so
	// first-run initialization in migration tests never writes plaintext
	// credentials into the source tree (CWD).
	prevCredFile := initialAdminCredentialsFileName
	initialAdminCredentialsFileName = filepath.Join(t.TempDir(), prevCredFile)
	global.DB = db
	service.DB = db
	global.Config = config.Config{Gorm: config.Gorm{Type: dbType}}
	lg := logrus.New()
	var migrationErrors bytes.Buffer
	lg.SetLevel(logrus.ErrorLevel)
	lg.SetOutput(&migrationErrors)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(migrationErrors.String())
		}
	})
	global.Logger, service.Logger = lg, lg
	global.Localizer = func(lang string) *i18n.Localizer {
		return i18n.NewLocalizer(i18n.NewBundle(language.English), "en")
	}
	service.AllService = &service.Service{}
	t.Cleanup(func() {
		global.DB, global.Config, global.Logger, global.Localizer = prevDB, prevConfig, prevLogger, prevLocalizer
		service.DB, service.AllService, service.Logger = prevServiceDB, prevAllService, prevServiceLogger
		initialAdminCredentialsFileName = prevCredFile
		_ = sqlDB.Close()
	})
	return db
}

func maxVersion(t *testing.T, db *gorm.DB) uint {
	t.Helper()
	var v model.Version
	if err := db.Order("version DESC").First(&v).Error; err != nil {
		t.Fatalf("versions table must have a row: %v", err)
	}
	return v.Version
}

// TestMigrate266FailsClosedOnDuplicatePeers 按"旧库存在重复 peers.id"的
// 真实迁移场景验证 v266 的失败语义：
//
//	重复 ID 存在 → Migrate(266) 建唯一索引失败 → versions 不得出现 266
//	清理重复 ID → 再次 Migrate(266) → 索引建成 → versions = 266
//
// 修复前 Migrate() 在 AutoMigrate 失败后仍写入版本号，会把环境永久
// 标记为"迁移成功"（假迁移成功）；修复后失败保持 265，下次启动重试。
func TestMigrate266FailsClosedOnDuplicatePeers(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate_guard_dup?mode=memory&cache=shared")

	// 基线：按 265 完成迁移（等价于"266 之前的旧部署"）
	Migrate(265)
	if got := maxVersion(t, db); got != 265 {
		t.Fatalf("baseline version should be 265, got %d", got)
	}
	// 模拟旧库状态：当时还没有唯一索引，且历史上存在重复 id 行
	if err := db.Exec("DROP INDEX IF EXISTS idx_peers_id_unique").Error; err != nil {
		t.Fatalf("drop unique index: %v", err)
	}
	if err := db.Exec("INSERT INTO peers (id, uuid) VALUES ('dup-1',''),('dup-1','')").Error; err != nil {
		t.Fatalf("insert duplicate-id rows: %v", err)
	}
	var dupCount int64
	db.Model(&model.Peer{}).Where("id = ?", "dup-1").Count(&dupCount)
	if dupCount != 2 {
		t.Fatalf("expected 2 rows for dup-1, got %d", dupCount)
	}

	// 第一次迁移 266：唯一索引创建必须失败，且不得记录 266
	Migrate(266)
	if got := maxVersion(t, db); got != 265 {
		t.Fatalf("failed migration must NOT record version 266, versions max = %d", got)
	}
	var idxCount int64
	db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_peers_id_unique'").Scan(&idxCount)
	if idxCount != 0 {
		t.Fatal("unique index must not exist after failed migration")
	}
	// 重复行仍在（服务未中断，数据未被破坏）
	db.Model(&model.Peer{}).Where("id = ?", "dup-1").Count(&dupCount)
	if dupCount != 2 {
		t.Fatalf("duplicate rows must remain intact, got %d", dupCount)
	}

	// 管理员清理重复数据（保留一行）后，再次迁移必须成功
	if err := db.Exec("DELETE FROM peers WHERE id = 'dup-1' AND row_id <> (SELECT MIN(row_id) FROM peers WHERE id = 'dup-1')").Error; err != nil {
		t.Fatalf("dedupe: %v", err)
	}
	Migrate(266)
	if got := maxVersion(t, db); got != 266 {
		t.Fatalf("successful retry must record version 266, versions max = %d", got)
	}
	db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_peers_id_unique'").Scan(&idxCount)
	if idxCount != 1 {
		t.Fatal("unique index must exist after successful migration")
	}
	var idxSQL string
	db.Raw("SELECT sql FROM sqlite_master WHERE type='index' AND name='idx_peers_id_unique'").Scan(&idxSQL)
	if idxSQL == "" || !strings.Contains(strings.ToUpper(idxSQL), "UNIQUE INDEX") {
		t.Fatalf("index must be a UNIQUE index, got %q", idxSQL)
	}
}

// TestMigrateAndDatabaseAutoUpdatePropagateErrors 迁移失败必须向调用方返回
// 错误，InitGlobal 才能 Fatalf 阻止启动；否则版本事务失败（如会话失效删除
// 失败）时服务仍会带着旧 token 启动。
func TestMigrateAndDatabaseAutoUpdatePropagateErrors(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate_error_propagation?mode=memory&cache=shared")

	if err := Migrate(265); err != nil {
		t.Fatalf("baseline migration failed: %v", err)
	}
	if err := db.Exec("DROP INDEX IF EXISTS idx_peers_id_unique").Error; err != nil {
		t.Fatalf("drop unique index: %v", err)
	}
	if err := db.Exec("INSERT INTO peers (id, uuid) VALUES ('dup-err',''),('dup-err','')").Error; err != nil {
		t.Fatalf("insert duplicate-id rows: %v", err)
	}

	// Migrate 必须返回错误而不是静默记录版本。
	if err := Migrate(266); err == nil {
		t.Fatal("Migrate must return an error when the unique index guard fails")
	}
	if got := maxVersion(t, db); got != 265 {
		t.Fatalf("failed migration must NOT record version 266, got %d", got)
	}
	// DatabaseAutoUpdate 必须把迁移错误传播给 InitGlobal。
	if err := DatabaseAutoUpdate(); err == nil {
		t.Fatal("DatabaseAutoUpdate must propagate migration errors")
	}

	// 数据修复后两者都必须成功。
	if err := db.Exec("DELETE FROM peers WHERE id = 'dup-err' AND row_id <> (SELECT MIN(row_id) FROM peers WHERE id = 'dup-err')").Error; err != nil {
		t.Fatalf("dedupe: %v", err)
	}
	if err := DatabaseAutoUpdate(); err != nil {
		t.Fatalf("DatabaseAutoUpdate must succeed after repair: %v", err)
	}
	if got := maxVersion(t, db); got != DatabaseVersion {
		t.Fatalf("successful migration must record version %d, got %d", DatabaseVersion, got)
	}
}

// TestMigrate266GuardRejectsWrongColumnIndex 第四轮复审 P2 回归：
// "假迁移成功"的另一类来源——旧库/手工改库中已存在同名、且是 UNIQUE
// 的索引，但建在错误的列上（如 row_id）。AutoMigrate 对同名索引会
// 静默跳过，若守卫只查"索引名 + UNIQUE"就会把 266 记为成功。
// 守卫必须确认索引列恰好是单列 id，否则拒绝记录版本号。
func TestMigrate266GuardRejectsWrongColumnIndex(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate_guard_wrongcol?mode=memory&cache=shared")

	Migrate(265)
	if got := maxVersion(t, db); got != 265 {
		t.Fatalf("baseline version should be 265, got %d", got)
	}
	// 模拟手工改库：同名唯一索引存在，但列是 row_id
	// （Migrate(265) 的 AutoMigrate 已按 model 标签建好正确的索引，先删掉）
	if err := db.Exec("DROP INDEX IF EXISTS idx_peers_id_unique").Error; err != nil {
		t.Fatalf("drop auto-created index: %v", err)
	}
	if err := db.Exec("CREATE UNIQUE INDEX idx_peers_id_unique ON peers (row_id)").Error; err != nil {
		t.Fatalf("create wrong-column unique index: %v", err)
	}

	Migrate(266)
	if got := maxVersion(t, db); got != 265 {
		t.Fatalf("wrong-column unique index must NOT be counted as successful migration, versions max = %d", got)
	}

	// 管理员把索引建到正确的列后，重试必须成功
	if err := db.Exec("DROP INDEX idx_peers_id_unique").Error; err != nil {
		t.Fatalf("drop wrong index: %v", err)
	}
	if err := db.Exec("CREATE UNIQUE INDEX idx_peers_id_unique ON peers (id)").Error; err != nil {
		t.Fatalf("create correct index: %v", err)
	}
	Migrate(266)
	if got := maxVersion(t, db); got != 266 {
		t.Fatalf("retry with correct single-column index must record 266, got %d", got)
	}
}

// TestEnsurePeersIdUniqueIndexColumnChecks 守卫的列级校验矩阵：
// 无索引 / 错列唯一索引 / 复合列唯一索引 / 非唯一索引 都必须拒绝，
// 只有"peers 表 + UNIQUE + 恰好单列 id"才通过。
func TestEnsurePeersIdUniqueIndexColumnChecks(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate_guard_cols?mode=memory&cache=shared")
	Migrate(265)

	exec := func(sql string) {
		t.Helper()
		if err := db.Exec(sql).Error; err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}

	exec("DROP INDEX IF EXISTS idx_peers_id_unique")
	if ensurePeersIdUniqueIndex() {
		t.Fatal("no index: guard must reject")
	}

	exec("CREATE UNIQUE INDEX idx_peers_id_unique ON peers (row_id)")
	if ensurePeersIdUniqueIndex() {
		t.Fatal("unique index on wrong column (row_id): guard must reject")
	}

	exec("DROP INDEX idx_peers_id_unique")
	exec("CREATE UNIQUE INDEX idx_peers_id_unique ON peers (id, uuid)")
	if ensurePeersIdUniqueIndex() {
		t.Fatal("composite-column unique index (id, uuid): guard must reject")
	}

	exec("DROP INDEX idx_peers_id_unique")
	exec("CREATE INDEX idx_peers_id_unique ON peers (id)")
	if ensurePeersIdUniqueIndex() {
		t.Fatal("non-unique index on id: guard must reject")
	}

	exec("DROP INDEX idx_peers_id_unique")
	exec("CREATE UNIQUE INDEX idx_peers_id_unique ON peers (id)")
	if !ensurePeersIdUniqueIndex() {
		t.Fatal("unique single-column index on id: guard must accept")
	}
}

func TestMigrationAcrossDatabases(t *testing.T) {
	for _, engine := range []struct {
		name       string
		dsnEnv     string
		open       func(string) gorm.Dialector
		badIndexes []string
	}{
		{config.TypeSqlite, "", sqlite.Open, []string{
			`CREATE UNIQUE INDEX idx_peers_id_unique ON peers (id) WHERE id <> ''`,
			`CREATE UNIQUE INDEX idx_peers_id_unique ON peers (lower(id))`,
		}},
		{config.TypeMysql, "RUSTDESK_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}, []string{`CREATE UNIQUE INDEX idx_peers_id_unique ON peers (id(8))`}},
		{config.TypePostgresql, "RUSTDESK_TEST_POSTGRES_DSN", postgres.Open, []string{
			`CREATE UNIQUE INDEX idx_peers_id_unique ON peers (id) WHERE id <> ''`,
			`CREATE UNIQUE INDEX idx_peers_id_unique ON peers (lower(id))`,
		}},
	} {
		t.Run(engine.name, func(t *testing.T) {
			dsn := "file:migration_matrix?mode=memory&cache=shared"
			if engine.dsnEnv != "" {
				dsn = os.Getenv(engine.dsnEnv)
				if dsn == "" {
					t.Skipf("%s is unset", engine.dsnEnv)
				}
			}
			db := setupMigrationDatabase(t, engine.open(dsn), engine.name)
			if db.Migrator().HasTable(&model.Version{}) || db.Migrator().HasTable(&model.Peer{}) {
				t.Fatal("an empty migration test database is required")
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const index = "idx_peers_id_unique"
			checkVersion := func(want uint) {
				t.Helper()
				if version := maxVersion(t, db); version != want {
					t.Fatalf("migration version = %d, want %d", version, want)
				}
			}

			DatabaseAutoUpdate()
			checkVersion(DatabaseVersion)
			var defaultAdmins int64
			must(db.Model(&model.User{}).Where("username = ?", "admin").Count(&defaultAdmins).Error)
			if defaultAdmins != 1 || !ensurePeersIdUniqueIndex() {
				t.Fatal("fresh install did not create its administrator and device ID index")
			}

			must(db.Migrator().DropIndex(&model.Peer{}, index))
			must(db.Model(&model.Version{}).Where("version = ?", DatabaseVersion).Update("version", 265).Error)
			first, second := model.Peer{Id: "sample-peer"}, model.Peer{Id: "sample-peer"}
			must(db.Create(&first).Error)
			must(db.Create(&second).Error)
			DatabaseAutoUpdate()
			checkVersion(265)
			var duplicates int64
			must(db.Model(&model.Peer{}).Where("id = ?", first.Id).Count(&duplicates).Error)
			if duplicates != 2 {
				t.Fatal("failed migration modified duplicate data")
			}
			if engine.name == config.TypePostgresql {
				if err := db.Exec("CREATE UNIQUE INDEX CONCURRENTLY idx_peers_id_unique ON peers (id)").Error; err == nil {
					t.Fatal("expected concurrent index creation to fail for duplicate data")
				}
			}
			must(db.Delete(&second).Error)
			if engine.name == config.TypePostgresql {
				if !db.Migrator().HasIndex(&model.Peer{}, index) || ensurePeersIdUniqueIndex() {
					t.Fatal("invalid PostgreSQL index must exist and fail the guard")
				}
				DatabaseAutoUpdate()
				checkVersion(265)
				must(db.Migrator().DropIndex(&model.Peer{}, index))
			}
			DatabaseAutoUpdate()
			checkVersion(DatabaseVersion)
			if err := db.Create(&model.Peer{Id: first.Id}).Error; err == nil {
				t.Fatal("repaired database accepted a duplicate device ID")
			}

			must(db.Model(&model.Version{}).Where("version = ?", DatabaseVersion).Update("version", 266).Error)
			must(db.Migrator().DropIndex(&model.Peer{}, index))
			for _, ddl := range engine.badIndexes {
				must(db.Exec(ddl).Error)
				DatabaseAutoUpdate()
				checkVersion(266)
				must(db.Migrator().DropIndex(&model.Peer{}, index))
			}
			DatabaseAutoUpdate()
			checkVersion(DatabaseVersion)

			// Simulate the v267 schema, then exercise the newly migrated ownership data.
			must(db.Model(&model.Version{}).Where("version = ?", DatabaseVersion).Update("version", 267).Error)
			must(db.Migrator().DropTable(&model.PeerOwnershipAudit{}))
			must(db.Migrator().DropIndex(&model.UserToken{}, "idx_user_tokens_pending_device"))
			must(db.Exec("ALTER TABLE user_tokens DROP COLUMN pending_claim_until").Error)
			must(db.Exec("ALTER TABLE peers DROP COLUMN initial_claim_closed").Error)
			DatabaseAutoUpdate()
			checkVersion(DatabaseVersion)
			if !db.Migrator().HasIndex(&model.UserToken{}, "idx_user_tokens_pending_device") {
				t.Fatal("pending claim index was not migrated")
			}

			var operator model.User
			must(db.Where("username = ?", "admin").First(&operator).Error)
			peer := model.Peer{Id: "pending-device", Uuid: "SampleUUID"}
			must(db.Create(&peer).Error)
			session := model.UserToken{UserId: operator.Id, Token: "matrix-session", DeviceId: peer.Id,
				DeviceUuid: "sampleuuid", ExpiredAt: time.Now().Add(time.Hour).Unix(), PendingClaimUntil: time.Now().Add(time.Minute).Unix()}
			must(db.Create(&session).Error)
			peers := &service.PeerService{}
			must(peers.FinalizeInitialDeviceClaim(peer.Id, peer.Uuid))
			if stored := peers.FindById(peer.Id); stored.UserId != 0 {
				t.Fatal("a pending UUID with different case was incorrectly accepted")
			}
			must(db.Model(&session).Update("device_uuid", peer.Uuid).Error)
			must(peers.FinalizeInitialDeviceClaim(peer.Id, peer.Uuid))
			if stored := peers.FindById(peer.Id); stored.UserId != operator.Id || !stored.InitialClaimClosed {
				t.Fatal("the live session did not claim the registered device")
			}
			must(db.First(&session).Error)
			if session.PendingClaimUntil != 0 {
				t.Fatal("claim was not consumed")
			}
			changed, err := peers.TransferDeviceOwner(&operator, peer.Id, peer.Uuid, operator.Id, 0)
			must(err)
			if !changed {
				t.Fatal("administrator release failed")
			}
			audit, err := peers.OwnershipAudit(1, 10)
			must(err)
			// Issue #30 finding 17: the automatic initial claim is audited too,
			// so the trail now holds the claim followed by the admin release
			// (entries are ordered newest first).
			if audit.Total != 2 ||
				audit.Entries[0].Action != "release" || audit.Entries[0].Result != "success" ||
				audit.Entries[1].Action != "claim" || audit.Entries[1].Result != "success" ||
				audit.Entries[1].NewOwnerID != operator.Id || audit.Entries[1].PreviousOwnerID != 0 {
				t.Fatalf("unexpected release audit: %+v", audit)
			}

			// v268 recorded release decisions without a separate self-claim flag.
			legacyDevices := []struct {
				id          string
				owner       uint
				wantAllowed bool
			}{
				{"older-unowned", 0, true},
				{"older-owned", operator.Id, true},
				{"rejected-release", 0, true},
				{"later-assigned", 0, true},
				{"CaseExact", 0, true},
			}
			for _, fixture := range legacyDevices {
				must(db.Create(&model.Peer{Id: fixture.id, Uuid: "MatrixUUID", UserId: fixture.owner}).Error)
			}
			for _, entry := range []model.PeerOwnershipAudit{
				{DeviceID: peer.Id, Action: "assign", Result: "rejected"},
				{DeviceID: "older-owned", Action: "release", Result: "success"},
				{DeviceID: "rejected-release", Action: "release", Result: "rejected"},
				{DeviceID: "later-assigned", Action: "release", Result: "success"},
				{DeviceID: "later-assigned", Action: "assign", Result: "success"},
				{DeviceID: "caseexact", Action: "release", Result: "success"},
			} {
				entry.ActorID = operator.Id
				entry.OccurredAt = time.Now().Unix()
				must(db.Create(&entry).Error)
			}
			must(db.Model(&model.Version{}).Where("version = ?", DatabaseVersion).Update("version", 268).Error)
			must(db.Exec("ALTER TABLE peers DROP COLUMN self_claim_allowed").Error)
			if engine.name == config.TypePostgresql {
				// Simulate the connection restart that accompanies a deployment.
				// The fixture used SELECT * before removing the column, so an old
				// prepared result shape cannot be reused after it is added again.
				pool, err := db.DB()
				must(err)
				pool.SetMaxIdleConns(0)
				pool.SetMaxIdleConns(1)
			}
			DatabaseAutoUpdate()
			checkVersion(DatabaseVersion)
			var released model.Peer
			must(db.Where("id = ?", peer.Id).First(&released).Error)
			if released.UserId != 0 || released.SelfClaimAllowed == nil || released.AllowsSelfClaim() {
				t.Fatalf("v268 release was not preserved: %+v", released)
			}
			for _, fixture := range legacyDevices {
				if stored := peers.FindById(fixture.id); stored.UserId != fixture.owner || stored.SelfClaimAllowed == nil || stored.AllowsSelfClaim() != fixture.wantAllowed {
					t.Fatalf("v269 migration changed legacy device %s incorrectly: %+v", fixture.id, stored)
				}
			}
		})
	}
}

func TestDeviceReleasePolicyMigrationRollsBackBeforeRecordingVersion(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:release_policy_retry?mode=memory&cache=shared")
	Migrate(268)
	for _, id := range []string{"released-peer", "other-peer"} {
		if err := db.Exec("INSERT INTO peers (id, uuid) VALUES (?, ?)", id, "sample-uuid").Error; err != nil {
			t.Fatal(err)
		}
	}
	entry := model.PeerOwnershipAudit{
		DeviceID: "released-peer", Action: "release", Result: "success", OccurredAt: time.Now().Unix(),
	}
	if err := db.Create(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TRIGGER reject_release_policy BEFORE UPDATE OF self_claim_allowed ON peers
		WHEN OLD.id = 'other-peer' BEGIN SELECT RAISE(FAIL, 'test migration fault'); END`).Error; err != nil {
		t.Fatal(err)
	}

	Migrate(DatabaseVersion)
	if got := maxVersion(t, db); got != 268 {
		t.Fatalf("failed backfill recorded version %d", got)
	}
	peers := &service.PeerService{}
	for _, id := range []string{"released-peer", "other-peer"} {
		if peer := peers.FindById(id); peer.SelfClaimAllowed != nil || peer.AllowsSelfClaim() {
			t.Fatalf("incomplete backfill should leave %s ineligible for self-claim", id)
		}
	}

	if err := db.Exec("DROP TRIGGER reject_release_policy").Error; err != nil {
		t.Fatal(err)
	}
	Migrate(DatabaseVersion)
	if got := maxVersion(t, db); got != DatabaseVersion {
		t.Fatalf("migration retry recorded version %d", got)
	}
	if released, other := peers.FindById("released-peer"), peers.FindById("other-peer"); released.SelfClaimAllowed == nil || released.AllowsSelfClaim() || !other.AllowsSelfClaim() {
		t.Fatalf("successful retry wrote incorrect policies: released=%+v other=%+v", released, other)
	}
}

// TestLdapAdminManagedMarkerBackfill 验证版本 273 的角色来源标记回填：
// 既有 LDAP 管理员被标记，LDAP 普通用户与本地管理员不受影响；重复执行幂等。
func TestLdapAdminManagedMarkerBackfill(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:ldap_admin_marker_backfill?mode=memory&cache=shared")
	if err := Migrate(ldapSessionSourceVersion); err != nil {
		t.Fatalf("baseline migration failed: %v", err)
	}
	admin := true
	for _, user := range []model.User{
		{Username: "ldap-admin", AuthSource: model.AuthSourceLDAP, IsAdmin: &admin},
		{Username: "ldap-user", AuthSource: model.AuthSourceLDAP},
		{Username: "local-admin", AuthSource: model.AuthSourceLocal, IsAdmin: &admin},
	} {
		if err := db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ldapAdminSourceVersion); err != nil {
		t.Fatalf("version 273 migration failed: %v", err)
	}
	marker := func(username string) bool {
		t.Helper()
		var user model.User
		if err := db.Where("username = ?", username).First(&user).Error; err != nil {
			t.Fatal(err)
		}
		return user.LdapAdminManaged
	}
	if !marker("ldap-admin") {
		t.Fatal("existing LDAP administrator was not marked ldap_admin_managed")
	}
	if marker("ldap-user") || marker("local-admin") {
		t.Fatal("non-LDAP-admin accounts were marked unexpectedly")
	}
	// 幂等：再次执行不得改变标记或报错。
	if err := Migrate(ldapAdminSourceVersion); err != nil {
		t.Fatalf("repeat migration failed: %v", err)
	}
	if !marker("ldap-admin") {
		t.Fatal("repeat migration cleared the LDAP admin marker")
	}
}

func TestEmergencyAdminIsolationMigrationInvalidatesExistingSessions(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:emergency_admin_isolation_migration?mode=memory&cache=shared")
	// 270 is the last real version before 272; no version 271 exists.
	Migrate(ldapSessionSourceVersion)
	user := model.User{Username: "legacy-local-admin", AuthSource: model.AuthSourceLocal}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	session := model.UserToken{UserId: user.Id, Token: "pre-isolation-session", ExpiredAt: time.Now().Add(time.Hour).Unix()}
	if err := db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}

	Migrate(emergencyAdminIsolationVersion)

	var count int64
	if err := db.Model(&model.UserToken{}).Where("token = ?", "pre-isolation-session").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("pre-isolation session count after migration = %d, want 0", count)
	}
	var version model.Version
	if err := db.Order("version DESC").First(&version).Error; err != nil {
		t.Fatal(err)
	}
	if version.Version != emergencyAdminIsolationVersion {
		t.Fatalf("migration version = %d, want %d", version.Version, emergencyAdminIsolationVersion)
	}
}

// TestDeliverInitialAdminCredentials 回归 Issue #30 26：初始凭证写入 0600
// 权限的一次性文件，包含用户名、密码与清理指引；明文密码不再进入持久日志
// （日志侧由 Migrate 中的 Warn 消息保证只提示文件路径）。
func TestDeliverInitialAdminCredentials(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, initialAdminCredentialsFileName)
	pwd := "Str0ngTestPassword123"
	if err := deliverInitialAdminCredentials(path, "admin", pwd); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("credentials file mode = %o, want 0600", perm)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(content)
	if !strings.Contains(s, "admin") || !strings.Contains(s, pwd) {
		t.Fatalf("credentials file missing username/password: %q", s)
	}
	if !strings.Contains(strings.ToLower(s), "delete this file") {
		t.Fatal("credentials file missing cleanup instruction")
	}

	// Re-review P1-1: overwriting a pre-existing broader-permission file must
	// tighten the mode back to 0600 — os.WriteFile alone leaves the old mode.
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := deliverInitialAdminCredentials(path, "admin", pwd); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("overwritten credentials file mode = %o, want 0600", perm)
	}
}

// TestInitialAdminRetryAfterWriteFailure 回归 Issue #30 复审 P1-8：首次初始化的
// 凭证/管理员写入失败后，重启必须能安全重试并恰好创建一个可用初始管理员。
// 修复前：版本号先于管理员创建提交，写入失败后重启时 Migrate 因版本已记录而
// 跳过、vc==1 门禁也失效——部署将永远没有管理员。
func TestInitialAdminRetryAfterWriteFailure(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:initial_admin_retry?mode=memory&cache=shared")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// 让凭证写入失败：指向一个不存在的目录。
	origFile := initialAdminCredentialsFileName
	initialAdminCredentialsFileName = filepath.Join(t.TempDir(), "missing", "creds.txt")
	defer func() { initialAdminCredentialsFileName = origFile }()

	// 首次启动：版本提交但凭证写入失败 → 返回错误，且没有管理员。
	if err := DatabaseAutoUpdate(); err == nil {
		t.Fatal("first run must fail when the credentials file cannot be written")
	}
	var admins int64
	must(db.Model(&model.User{}).Where("username = ?", "admin").Count(&admins).Error)
	if admins != 0 {
		t.Fatalf("admin must not exist after a failed first run, got %d", admins)
	}

	// 修复（凭证路径可用）后重启：必须重试并恰好创建一个可用管理员。
	initialAdminCredentialsFileName = filepath.Join(t.TempDir(), "creds.txt")
	if err := DatabaseAutoUpdate(); err != nil {
		t.Fatalf("restart after repair must succeed: %v", err)
	}
	var admin model.User
	must(db.Where("username = ?", "admin").First(&admin).Error)
	if admin.Password == "" {
		t.Fatal("initial admin must have a usable (non-empty) password hash")
	}
	if admin.IsAdmin == nil || !*admin.IsAdmin {
		t.Fatal("initial admin must be an administrator")
	}

	// 幂等：再次启动不得重复创建管理员（也不重复建组）。
	if err := DatabaseAutoUpdate(); err != nil {
		t.Fatalf("idempotent restart must succeed: %v", err)
	}
	must(db.Model(&model.User{}).Where("username = ?", "admin").Count(&admins).Error)
	if admins != 1 {
		t.Fatalf("restart must not duplicate the initial admin, got %d", admins)
	}
	var groups int64
	must(db.Model(&model.Group{}).Count(&groups).Error)
	if groups > 2 {
		t.Fatalf("restart must not duplicate groups, got %d", groups)
	}
}

// TestInitialAdminNotRecreatedAfterDeletion 回归 Issue #30 复审 b3b7138e P1-D：
// 首次初始化已完成（标记已持久化）后，管理员按管理要求删除默认账号，重启
// 不得重建该管理员、不得生成新凭证。修复前：创建条件只看 admin 用户名是否
// 存在，已删除的默认账号会在重启时被重新创建并再次写出明文凭证。
func TestInitialAdminNotRecreatedAfterDeletion(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:initial_admin_no_recreate?mode=memory&cache=shared")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// 首次启动：创建管理员并持久化初始化标记。
	if err := DatabaseAutoUpdate(); err != nil {
		t.Fatal(err)
	}
	var admin model.User
	must(db.Where("username = ?", "admin").First(&admin).Error)

	// 管理员按管理要求删除默认账号，并取走/删除凭证文件。
	must(db.Delete(&model.User{}, admin.Id).Error)
	must(os.Remove(initialAdminCredentialsFileName))

	// 重启：初始化已完成（标记存在）——不重建管理员、不再写凭证。
	if err := DatabaseAutoUpdate(); err != nil {
		t.Fatalf("restart after admin removal must succeed: %v", err)
	}
	var admins int64
	must(db.Model(&model.User{}).Where("username = ?", "admin").Count(&admins).Error)
	if admins != 0 {
		t.Fatalf("removed default admin must not be recreated, got %d", admins)
	}
	if _, err := os.Stat(initialAdminCredentialsFileName); !os.IsNotExist(err) {
		t.Fatal("restart must not regenerate the initial credentials file")
	}
}

// TestLegacy273UpgradeBackfillsInitMarker 回归 Issue #30 复审 1e6504d0 P1-1：
// 273 版存量库升级时，旧逻辑（273 → 273）整体跳过迁移，initialization_markers
// 表不会创建，启动检查查询该表直接报错终止启动。目标版本升至 274 后：迁移
// 重建该表并为已完成初始化的存量库回填标记——即使默认管理员已被删除或改名
// （且另有管理员），升级与再次重启都不会重建账号、不再写出新凭证。
func TestLegacy273UpgradeBackfillsInitMarker(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	scenarios := []struct {
		name        string
		removeAdmin bool // true：默认管理员已删除/改名，且另有管理员
	}{
		{name: "admin_kept"},
		{name: "admin_removed_with_other_admin", removeAdmin: true},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			db := setupMigrateTestEnv(t, "file:legacy273_"+sc.name+"?mode=memory&cache=shared")
			// 新代码首次启动：创建管理员、标记与 274 版本行。
			must(DatabaseAutoUpdate())
			// 构造成 273 存量库：删除标记表、版本回退到 273，并按场景
			// 处理默认管理员账号。
			must(db.Migrator().DropTable(&model.InitializationMarker{}))
			must(db.Exec("UPDATE versions SET version = 273").Error)
			if sc.removeAdmin {
				must(db.Model(&model.User{}).Where("username = ?", "admin").
					Update("username", "former-admin").Error)
				isAdmin := true
				must(db.Create(&model.User{
					Username: "other-admin", AuthSource: model.AuthSourceLocal,
					Status: model.COMMON_STATUS_ENABLE, IsAdmin: &isAdmin, GroupId: 1,
				}).Error)
			}
			// 运维已取走凭证文件。
			must(os.Remove(initialAdminCredentialsFileName))
			// 升级 + 再次重启。
			must(DatabaseAutoUpdate())
			must(DatabaseAutoUpdate())
			// 标记已在迁移中回填。
			var markers int64
			must(db.Model(&model.InitializationMarker{}).Count(&markers).Error)
			if markers != 1 {
				t.Fatalf("initialization markers = %d, want 1 (backfilled on upgrade)", markers)
			}
			// 不重建默认管理员账号、不写出新凭证。
			var admins int64
			must(db.Model(&model.User{}).Where("username = ?", "admin").Count(&admins).Error)
			if sc.removeAdmin {
				if admins != 0 {
					t.Fatalf("removed default admin must not be re-created on legacy upgrade, got %d", admins)
				}
			} else if admins != 1 {
				t.Fatalf("kept admin must remain after legacy upgrade, got %d", admins)
			}
			if _, err := os.Stat(initialAdminCredentialsFileName); !os.IsNotExist(err) {
				t.Fatal("legacy upgrade must not write new initial credentials")
			}
		})
	}
}

// TestMigrate245HistoricalFailureKeepsOldVersion 回归 Issue #30 复审 3d77c1f8
// #13：245/246 历史数据迁移现已移入 Migrate 事务内、在版本行提交**之前**执行，
// 且错误向上传播。历史步骤失败时必须中止迁移、保持旧版本（不记录新版本），并
// 可在下次启动重试。Issue #30 复审 74288a16 跟进：从 SQLite 扩展到真实
// MySQL/PostgreSQL（各方言的失败注入触发器）。MySQL/PG 用**独立**测试库
// （RUSTDESK_TEST_*_MIGRATE_DSN），因为跨库矩阵独占 rustdesk_test 且要求其
// 为空。
func TestMigrate245HistoricalFailureKeepsOldVersion(t *testing.T) {
	for _, engine := range []struct {
		name        string
		dsnEnv      string
		open        func(string) gorm.Dialector
		failTrigger []string // 方言特定：让任意 oauths UPDATE 失败（逐条执行）
		dropTrigger []string // 修复：逐条移除（PG 驱动不接受多语句串）
	}{
		{config.TypeSqlite, "", sqlite.Open,
			[]string{"CREATE TRIGGER fail_oauth_update BEFORE UPDATE ON oauths BEGIN SELECT RAISE(ABORT, 'oauths update blocked'); END"},
			[]string{"DROP TRIGGER fail_oauth_update"}},
		{config.TypeMysql, "RUSTDESK_TEST_MYSQL_MIGRATE_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		},
			[]string{"CREATE TRIGGER fail_oauth_update BEFORE UPDATE ON oauths FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'oauths update blocked'"},
			[]string{"DROP TRIGGER fail_oauth_update"}},
		{config.TypePostgresql, "RUSTDESK_TEST_POSTGRES_MIGRATE_DSN", postgres.Open,
			[]string{
				`CREATE FUNCTION rdgen_fail_oauth_update() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'oauths update blocked'; END; $$ LANGUAGE plpgsql`,
				`CREATE TRIGGER fail_oauth_update BEFORE UPDATE ON oauths FOR EACH ROW EXECUTE FUNCTION rdgen_fail_oauth_update()`,
			},
			[]string{"DROP TRIGGER fail_oauth_update ON oauths", "DROP FUNCTION rdgen_fail_oauth_update()"}},
	} {
		t.Run(engine.name, func(t *testing.T) {
			dsn := "file:migrate245_hist?mode=memory&cache=shared"
			if engine.dsnEnv != "" {
				dsn = os.Getenv(engine.dsnEnv)
				if dsn == "" {
					t.Skipf("%s is unset", engine.dsnEnv)
				}
			}
			db := setupMigrationDatabase(t, engine.open(dsn), engine.name)
			if db.Migrator().HasTable(&model.Version{}) || db.Migrator().HasTable(&model.Oauth{}) {
				t.Fatal("an empty migration test database is required")
			}
			// 旧库：版本 244（低于 245/246）。
			if err := Migrate(244); err != nil {
				t.Fatalf("baseline Migrate(244): %v", err)
			}
			if v := maxVersion(t, db); v != 244 {
				t.Fatalf("baseline version = %d, want 244", v)
			}
			// 插入一行 oauth，使 245 迁移的 UPDATE 确实触及行；并注入触发器让任意
			// oauths UPDATE 失败，模拟历史迁移出错。
			if err := db.Create(&model.Oauth{Op: "google", ClientId: "cid", ClientSecret: "sec"}).Error; err != nil {
				t.Fatalf("seed oauth row: %v", err)
			}
			for _, stmt := range engine.failTrigger {
				if err := db.Exec(stmt).Error; err != nil {
					t.Fatalf("create trigger: %v", err)
				}
			}
			// 升级到 274 必须因 245 历史迁移出错而失败，且不得记录 274。
			if err := Migrate(274); err == nil {
				t.Fatal("Migrate(274) must fail when the 245 historical migration errors")
			}
			if v := maxVersion(t, db); v != 244 {
				t.Fatalf("version after failed migration = %d, want 244 (old version kept for retry)", v)
			}
			// 修复 + 重试：移除触发器后迁移完成并记录 274。
			for _, stmt := range engine.dropTrigger {
				if err := db.Exec(stmt).Error; err != nil {
					t.Fatalf("drop trigger: %v", err)
				}
			}
			if err := Migrate(274); err != nil {
				t.Fatalf("Migrate(274) after repair: %v", err)
			}
			if v := maxVersion(t, db); v != 274 {
				t.Fatalf("version after retry = %d, want 274", v)
			}
			// 成功重试后 245 迁移的效果已落库：oauth_type 由 op 同步而来。
			var oa model.Oauth
			if err := db.Where("op = ?", "google").First(&oa).Error; err != nil {
				t.Fatalf("read oauth row: %v", err)
			}
			if oa.OauthType != "google" {
				t.Fatalf("oauth_type = %q, want google (245 migration synced it from op)", oa.OauthType)
			}
		})
	}
}

// TestMigrate245DoesNotClobberCurrentFormatBindings verifies the Issue #30
// re-review d2d12332 P1-4 fix: the 245/246 historical migrations only touch rows
// that are provably in the pre-245 format. A database whose version row is
// missing (prevVersion=0 — the "business data present but version unknown"
// scenario the re-review flagged) must NOT have current-format bindings' valid
// oauth_type/op fields blanked out, while genuinely old-format rows are still
// migrated.
func TestMigrate245DoesNotClobberCurrentFormatBindings(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate245_clobber?mode=memory&cache=shared")
	// Baseline schema at 244, then empty the version table so the next Migrate
	// sees prevVersion=0 (unknown version with business data present).
	if err := Migrate(244); err != nil {
		t.Fatalf("baseline Migrate(244): %v", err)
	}
	if err := db.Where("version > ?", 0).Delete(&model.Version{}).Error; err != nil {
		t.Fatalf("empty version table: %v", err)
	}

	// Current-format user_third: OauthType/Op set, deprecated ThirdType empty.
	current := model.UserThird{UserId: 1, UnionId: "cur-union", ThirdType: "", OauthType: "google", Op: "google"}
	current.OauthUser = model.OauthUser{OpenId: "cur-openid", Email: "cur@example.com"}
	if err := db.Create(&current).Error; err != nil {
		t.Fatalf("seed current-format user_third: %v", err)
	}
	// Old-format user_third: ThirdType set, OauthType/Op empty (pre-245).
	legacy := model.UserThird{UserId: 2, UnionId: "legacy-union", ThirdType: "github", OauthType: "", Op: ""}
	legacy.OauthUser = model.OauthUser{OpenId: "legacy-openid"}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatalf("seed legacy-format user_third: %v", err)
	}
	// Current-format oauth: OauthType set (must not be overwritten).
	if err := db.Create(&model.Oauth{Op: "oidc", OauthType: "oidc", ClientId: "cid", ClientSecret: "sec"}).Error; err != nil {
		t.Fatalf("seed current-format oauth: %v", err)
	}

	if err := Migrate(274); err != nil {
		t.Fatalf("Migrate(274): %v", err)
	}

	var cur model.UserThird
	if err := db.Where("user_id = ?", 1).First(&cur).Error; err != nil {
		t.Fatalf("read current user_third: %v", err)
	}
	if cur.OauthType != "google" || cur.Op != "google" {
		t.Fatalf("current-format user_third clobbered: oauth_type=%q op=%q, want google/google", cur.OauthType, cur.Op)
	}
	var leg model.UserThird
	if err := db.Where("user_id = ?", 2).First(&leg).Error; err != nil {
		t.Fatalf("read legacy user_third: %v", err)
	}
	if leg.OauthType != "github" || leg.Op != "github" {
		t.Fatalf("legacy user_third not migrated: oauth_type=%q op=%q, want github/github", leg.OauthType, leg.Op)
	}
	var oa model.Oauth
	if err := db.Where("client_id = ?", "cid").First(&oa).Error; err != nil {
		t.Fatalf("read oauth: %v", err)
	}
	if oa.OauthType != "oidc" {
		t.Fatalf("current-format oauth clobbered: oauth_type=%q, want oidc", oa.OauthType)
	}
}

// TestMigrate245PreservesCurrentEmailsAndBackfillsLegacyOnly covers issue #30
// re-review 75bd7097 P1-1: the 245 email backfill must NOT overwrite a current
// OIDC user's real email with the OpenId (the OIDC sub, not an email), and must
// fill a legacy user's email only when it is still empty. It creates real user
// rows and mixes current/legacy bindings — the previous test only checked the
// binding fields and never created/checked the user rows.
func TestMigrate245PreservesCurrentEmailsAndBackfillsLegacyOnly(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate245_email?mode=memory&cache=shared")
	if err := Migrate(244); err != nil {
		t.Fatalf("baseline Migrate(244): %v", err)
	}
	if err := db.Where("version > ?", 0).Delete(&model.Version{}).Error; err != nil {
		t.Fatalf("empty version table: %v", err)
	}

	mkUser := func(username, email string) uint {
		u := model.User{Username: username, AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE, Email: email}
		if err := db.Create(&u).Error; err != nil {
			t.Fatalf("seed user %s: %v", username, err)
		}
		return u.Id
	}
	currentUID := mkUser("oidc-current", "current@example.org")
	legacyEmptyUID := mkUser("legacy-empty", "")
	legacyHasEmailUID := mkUser("legacy-hasemail", "existing@example.org")

	// Current OIDC binding: deprecated ThirdType empty; OpenId is the OIDC sub
	// (NOT an email). The user already has a real email that must survive.
	cur := model.UserThird{UserId: currentUID, UnionId: "cur-union", ThirdType: "", OauthType: "google", Op: "google"}
	cur.OauthUser = model.OauthUser{OpenId: "current-subject"}
	if err := db.Create(&cur).Error; err != nil {
		t.Fatalf("seed current binding: %v", err)
	}
	// Legacy Google email-flow binding: ThirdType='google', new columns empty;
	// OpenId holds the old email. User email empty -> backfilled.
	leg := model.UserThird{UserId: legacyEmptyUID, UnionId: "leg-union", ThirdType: "google", OauthType: "", Op: ""}
	leg.OauthUser = model.OauthUser{OpenId: "legacy@example.org"}
	if err := db.Create(&leg).Error; err != nil {
		t.Fatalf("seed legacy binding: %v", err)
	}
	// Legacy binding whose user ALREADY has an email -> preserved.
	leg2 := model.UserThird{UserId: legacyHasEmailUID, UnionId: "leg2-union", ThirdType: "google", OauthType: "", Op: ""}
	leg2.OauthUser = model.OauthUser{OpenId: "other@example.org"}
	if err := db.Create(&leg2).Error; err != nil {
		t.Fatalf("seed legacy binding with existing email: %v", err)
	}

	if err := Migrate(274); err != nil {
		t.Fatalf("Migrate(274): %v", err)
	}

	emailOf := func(id uint) string {
		var u model.User
		if err := db.Where("id = ?", id).First(&u).Error; err != nil {
			t.Fatalf("read user %d: %v", id, err)
		}
		return u.Email
	}
	if got := emailOf(currentUID); got != "current@example.org" {
		t.Fatalf("current OIDC user email clobbered: %q, want current@example.org (OpenId is the OIDC sub, not an email)", got)
	}
	if got := emailOf(legacyEmptyUID); got != "legacy@example.org" {
		t.Fatalf("legacy user email not backfilled: %q, want legacy@example.org", got)
	}
	if got := emailOf(legacyHasEmailUID); got != "existing@example.org" {
		t.Fatalf("legacy user existing email overwritten: %q, want existing@example.org", got)
	}
}

// TestMigrate245BackfillRequiresLegacyFlowAndValidEmail covers issue #30
// re-review 564f41f3 P1-2: the 245 email backfill must ONLY fill a user's empty
// email from a binding CONFIRMED to be the legacy Google email flow (op empty or
// 'google') AND whose OpenId is a valid email. A custom-IdP op, a non-email
// OpenId (OIDC sub), or a user with more than one candidate must be left
// untouched (email stays empty) for manual review. Re-running the migration is
// safe.
func TestMigrate245BackfillRequiresLegacyFlowAndValidEmail(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate245_p12?mode=memory&cache=shared")
	if err := Migrate(244); err != nil {
		t.Fatalf("baseline Migrate(244): %v", err)
	}
	if err := db.Where("version > ?", 0).Delete(&model.Version{}).Error; err != nil {
		t.Fatalf("empty version table: %v", err)
	}

	mkUser := func(username string) uint {
		u := model.User{Username: username, AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE, Email: ""}
		if err := db.Create(&u).Error; err != nil {
			t.Fatalf("seed user %s: %v", username, err)
		}
		return u.Id
	}
	// Case 1: custom-IdP op (NOT the legacy email flow) + non-email OpenId.
	customUID := mkUser("custom-idp-user")
	c1 := model.UserThird{UserId: customUID, UnionId: "c1-union", ThirdType: "google", OauthType: "", Op: "custom-idp"}
	c1.OauthUser = model.OauthUser{OpenId: "subject-3"}
	if err := db.Create(&c1).Error; err != nil {
		t.Fatalf("seed custom-idp binding: %v", err)
	}
	// Case 2: legacy-flow op (empty) but a NON-EMAIL OpenId (OIDC sub).
	nonEmailUID := mkUser("non-email-user")
	c2 := model.UserThird{UserId: nonEmailUID, UnionId: "c2-union", ThirdType: "google", OauthType: "", Op: ""}
	c2.OauthUser = model.OauthUser{OpenId: "subject-9"}
	if err := db.Create(&c2).Error; err != nil {
		t.Fatalf("seed non-email binding: %v", err)
	}
	// Case 3: a user with TWO legacy-flow candidates (ambiguous) -> untouched.
	ambigUID := mkUser("ambiguous-user")
	c3a := model.UserThird{UserId: ambigUID, UnionId: "c3a-union", ThirdType: "google", OauthType: "", Op: ""}
	c3a.OauthUser = model.OauthUser{OpenId: "a@example.org"}
	if err := db.Create(&c3a).Error; err != nil {
		t.Fatalf("seed ambiguous binding a: %v", err)
	}
	c3b := model.UserThird{UserId: ambigUID, UnionId: "c3b-union", ThirdType: "google", OauthType: "", Op: ""}
	c3b.OauthUser = model.OauthUser{OpenId: "b@example.org"}
	if err := db.Create(&c3b).Error; err != nil {
		t.Fatalf("seed ambiguous binding b: %v", err)
	}
	// Case 4: a genuine legacy-flow binding with a valid email -> backfilled.
	legitUID := mkUser("legit-user")
	c4 := model.UserThird{UserId: legitUID, UnionId: "c4-union", ThirdType: "google", OauthType: "", Op: ""}
	c4.OauthUser = model.OauthUser{OpenId: "real@example.org"}
	if err := db.Create(&c4).Error; err != nil {
		t.Fatalf("seed legit binding: %v", err)
	}

	if err := Migrate(274); err != nil {
		t.Fatalf("Migrate(274): %v", err)
	}
	// Duplicate run: re-running the migration must not fail or change results.
	if err := Migrate(274); err != nil {
		t.Fatalf("Migrate(274) rerun: %v", err)
	}

	emailOf := func(id uint) string {
		var u model.User
		if err := db.Where("id = ?", id).First(&u).Error; err != nil {
			t.Fatalf("read user %d: %v", id, err)
		}
		return u.Email
	}
	if got := emailOf(customUID); got != "" {
		t.Fatalf("custom-IdP binding must not backfill email: got %q, want empty", got)
	}
	if got := emailOf(nonEmailUID); got != "" {
		t.Fatalf("non-email OpenId must not backfill email: got %q, want empty", got)
	}
	if got := emailOf(ambigUID); got != "" {
		t.Fatalf("ambiguous user (multiple candidates) must not be backfilled: got %q, want empty", got)
	}
	if got := emailOf(legitUID); got != "real@example.org" {
		t.Fatalf("legacy-flow valid email not backfilled: got %q, want real@example.org", got)
	}
}

// TestMigrate245MixedFieldsPreserveOpAndSkipHybridEmail covers the two mixed-data
// risks from issue #30 review bc961bc6 P1-1: (1) an already-set op (custom IdP)
// must NOT be overwritten by third_type, and (2) a hybrid row that kept
// third_type='google' while already carrying oauth_type must NOT have its
// non-email OpenId (subject) backfilled into an empty user email.
func TestMigrate245MixedFieldsPreserveOpAndSkipHybridEmail(t *testing.T) {
	db := setupMigrateTestEnv(t, "file:migrate245_mixed?mode=memory&cache=shared")
	if err := Migrate(244); err != nil {
		t.Fatalf("baseline Migrate(244): %v", err)
	}
	if err := db.Where("version > ?", 0).Delete(&model.Version{}).Error; err != nil {
		t.Fatalf("empty version table: %v", err)
	}

	// (1) op preservation: new op already set + third_type set + oauth_type empty.
	opUser := model.User{Username: "op-preserve", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(&opUser).Error; err != nil {
		t.Fatalf("seed op user: %v", err)
	}
	opRow := model.UserThird{UserId: opUser.Id, UnionId: "op-union", ThirdType: "oidc", OauthType: "", Op: "custom-idp"}
	opRow.OauthUser = model.OauthUser{OpenId: "op-openid"}
	if err := db.Create(&opRow).Error; err != nil {
		t.Fatalf("seed op-preserve binding: %v", err)
	}

	// (2) hybrid email: new fields set (oauth_type='google') but third_type='google'
	// retained, user email EMPTY, OpenId is a non-email subject.
	hybUser := model.User{Username: "hybrid-email", AuthSource: model.AuthSourceLocal, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(&hybUser).Error; err != nil {
		t.Fatalf("seed hybrid user: %v", err)
	}
	hybRow := model.UserThird{UserId: hybUser.Id, UnionId: "hyb-union", ThirdType: "google", OauthType: "google", Op: "google"}
	hybRow.OauthUser = model.OauthUser{OpenId: "hybrid-subject"}
	if err := db.Create(&hybRow).Error; err != nil {
		t.Fatalf("seed hybrid binding: %v", err)
	}

	if err := Migrate(274); err != nil {
		t.Fatalf("Migrate(274): %v", err)
	}

	var gotOp model.UserThird
	if err := db.Where("user_id = ?", opUser.Id).First(&gotOp).Error; err != nil {
		t.Fatalf("read op-preserve binding: %v", err)
	}
	if gotOp.Op != "custom-idp" {
		t.Fatalf("op overwritten: %q, want custom-idp (third_type must not clobber an already-set op)", gotOp.Op)
	}
	if gotOp.OauthType != "oidc" {
		t.Fatalf("oauth_type not backfilled: %q, want oidc", gotOp.OauthType)
	}

	var hybU model.User
	if err := db.Where("id = ?", hybUser.Id).First(&hybU).Error; err != nil {
		t.Fatalf("read hybrid user: %v", err)
	}
	if hybU.Email != "" {
		t.Fatalf("hybrid record backfilled email with non-email source: %q, want empty", hybU.Email)
	}
}
