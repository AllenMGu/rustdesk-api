package service

import (
	"errors"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupLoginTestEnv(t *testing.T, dsn string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.UserThird{}, &model.LoginLog{}, &model.Peer{}, &model.PeerOwnershipAudit{}, &model.EmergencyAuthAudit{}, &model.ShareRecord{}, &model.Tag{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}

	prevDB, prevConfig, prevJwt, prevLogger, prevAll := DB, Config, Jwt, Logger, AllService
	DB = db
	Config = &config.Config{}
	Jwt = &jwt.Jwt{} // 空 Key → 走 crypto/rand 不透明 token 路径
	Logger = log.New()
	AllService = &Service{} // 嵌入 nil 服务指针，方法走包级 DB 全局（包内惯例）
	t.Cleanup(func() {
		DB, Config, Jwt, Logger, AllService = prevDB, prevConfig, prevJwt, prevLogger, prevAll
		_ = sqlDB.Close()
	})
}

// TestLoginSucceedsAndLinksToken 正常路径：token 行与登录日志同事务落库，
// 且 login_logs.user_token_id 指向具体 token 行（ut.Id）
func TestLoginSucceedsAndLinksToken(t *testing.T) {
	setupLoginTestEnv(t, "file:login_ok?mode=memory&cache=shared")
	u := &model.User{Username: "tester"}
	if err := DB.Create(u).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	us := &UserService{}
	llog := &model.LoginLog{UserId: u.Id, Client: model.LoginLogClientApp, Ip: "1.2.3.4", Uuid: "u-1", DeviceId: "d-1"}

	ut, err := us.Login(u, llog)
	if err != nil {
		t.Fatalf("login should succeed: %v", err)
	}
	if ut == nil || ut.Id == 0 || ut.Token == "" {
		t.Fatal("expected a concrete token row with non-empty token")
	}
	var stored *model.UserToken
	DB.Where("id = ?", ut.Id).First(&stored)
	if stored == nil || stored.Id == 0 {
		t.Fatal("token row must be persisted")
	}
	var storedLog *model.LoginLog
	DB.Where("user_id = ?", 1).First(&storedLog)
	if storedLog == nil || storedLog.Id == 0 {
		t.Fatal("login log must be persisted")
	}
	if storedLog.UserTokenId != ut.Id {
		t.Errorf("login log must reference the concrete token row, got %d want %d", storedLog.UserTokenId, ut.Id)
	}
}

// TestLoginFailsClosedWhenDBInsertFails 审查 P2：token 生成成功但 DB 写入
// 失败时，必须整体失败关闭——不返回 token、user_tokens 与 login_logs 都
// 不得留下半截数据。故障注入：触发器强制 login_logs INSERT 失败。
func TestLoginFailsClosedWhenDBInsertFails(t *testing.T) {
	setupLoginTestEnv(t, "file:login_fail?mode=memory&cache=shared")
	u := &model.User{Username: "tester"}
	if err := DB.Create(u).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := DB.Exec("CREATE TRIGGER fail_login_log BEFORE INSERT ON login_logs " +
		"BEGIN SELECT RAISE(ABORT, 'injected-fault'); END;").Error; err != nil {
		t.Fatalf("create fault trigger: %v", err)
	}

	us := &UserService{}
	llog := &model.LoginLog{UserId: u.Id, Client: model.LoginLogClientApp, Ip: "1.2.3.4"}

	ut, err := us.Login(u, llog)
	if err == nil {
		t.Fatal("expected error when the login log insert fails")
	}
	if ut != nil {
		t.Fatal("expected nil token on failure")
	}
	var tokens, logs int64
	DB.Model(&model.UserToken{}).Count(&tokens)
	DB.Model(&model.LoginLog{}).Count(&logs)
	if tokens != 0 {
		t.Errorf("user_tokens must be rolled back, got %d rows", tokens)
	}
	if logs != 0 {
		t.Errorf("login_logs must be rolled back, got %d rows", logs)
	}
}

func TestDeviceOwnershipThroughLoginAndAdminTransfer(t *testing.T) {
	setupLoginTestEnv(t, "file:login_ownership?mode=memory&cache=shared")
	admin := true
	first := &model.User{Username: "first-user"}
	second := &model.User{Username: "second-user"}
	operator := &model.User{Username: "operator", IsAdmin: &admin}
	device := &model.Peer{Id: "device-a", Uuid: "Abc123"}
	for _, row := range []any{first, second, operator, device, &model.Peer{Id: "device-b", Uuid: device.Uuid}} {
		if err := DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	users, peers := &UserService{}, &PeerService{}
	login := func(user *model.User, id, uuid string) *model.UserToken {
		t.Helper()
		token, err := users.Login(user, &model.LoginLog{UserId: user.Id, DeviceId: id, Uuid: uuid})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner := func(id string, want uint) {
		t.Helper()
		if got := peers.FindById(id).UserId; got != want {
			t.Fatalf("device %s owner = %d, want %d", id, got, want)
		}
	}
	login(first, device.Id, "abc123")
	login(first, "missing-device", device.Uuid)
	owner(device.Id, 0)
	firstToken := login(first, device.Id, device.Uuid)
	secondToken := login(second, device.Id, device.Uuid)
	owner(device.Id, first.Id)
	owner("device-b", 0)
	if err := users.Logout(second, secondToken.Token); err != nil {
		t.Fatal(err)
	}
	owner(device.Id, first.Id)
	for _, attempt := range []struct {
		actor   *model.User
		uuid    string
		current uint
		want    bool
	}{
		{first, device.Uuid, first.Id, false},
		{operator, "abc123", first.Id, false},
		{operator, device.Uuid, 0, false},
		{operator, device.Uuid, first.Id, true},
	} {
		changed, err := peers.TransferDeviceOwner(attempt.actor, device.Id, attempt.uuid, attempt.current, second.Id)
		if err != nil || changed != attempt.want {
			t.Fatalf("transfer result = (%v, %v), want %v", changed, err, attempt.want)
		}
	}
	if err := users.Logout(first, firstToken.Token); err != nil {
		t.Fatal(err)
	}
	owner(device.Id, second.Id)
}

func TestConcurrentDeviceClaimsPreserveOneOwner(t *testing.T) {
	setupLoginTestEnv(t, "file:login_ownership_race?mode=memory&cache=shared")
	device := &model.Peer{Id: "concurrent-device", Uuid: "synthetic-uuid"}
	if err := DB.Create(device).Error; err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		userID uint
		won    bool
		err    error
	}
	results := make(chan result, 12)
	for i := 1; i <= cap(results); i++ {
		go func(userID uint) {
			<-start
			won, err := setDeviceOwner(DB, device.Id, device.Uuid, 0, userID, false)
			results <- result{userID, won, err}
		}(uint(i))
	}
	close(start)
	var winner uint
	for i := 0; i < cap(results); i++ {
		res := <-results
		if res.err != nil {
			t.Error(res.err)
		}
		if res.won {
			if winner != 0 {
				t.Error("multiple initial device claims succeeded")
			}
			winner = res.userID
		}
	}
	if got := (&PeerService{}).FindById(device.Id).UserId; winner == 0 || got != winner {
		t.Fatalf("stored owner = %d, winning claim = %d", got, winner)
	}
}

func TestDeviceOwnershipPersistsAcrossLogoutAndConcurrentTransfer(t *testing.T) {
	setupLoginTestEnv(t, "file:ownership_sessions?mode=memory&cache=shared")
	Jwt = jwt.NewJwt("test-session-signing-key", time.Hour)
	admin := true
	operator := model.User{Username: "operator", IsAdmin: &admin}
	owner := model.User{Username: "owner"}
	target := model.User{Username: "target"}
	device := model.Peer{Id: "device", Uuid: "SampleUUID"}
	for _, row := range []any{&operator, &owner, &target, &device} {
		if err := DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	users, peers := &UserService{}, &PeerService{}
	if changed, err := peers.TransferDeviceOwner(&operator, device.Id, device.Uuid, 0, owner.Id); !changed || err != nil {
		t.Fatalf("assign: changed=%v err=%v", changed, err)
	}
	var sessions [2]*model.UserToken
	for i := range sessions {
		session, err := users.Login(&owner, &model.LoginLog{UserId: owner.Id, DeviceId: device.Id, Uuid: device.Uuid})
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = session
	}
	if sessions[0].Token == sessions[1].Token {
		t.Fatal("separate JWT sessions require distinct tokens")
	}
	if err := users.Logout(&owner, sessions[0].Token); err != nil {
		t.Fatal(err)
	}
	if peer := peers.FindById(device.Id); peer.UserId != owner.Id {
		t.Fatalf("logout of one session cleared administrator-assigned ownership: %+v", peer)
	}
	var remaining int64
	if err := DB.Model(&model.UserToken{}).Where("user_id = ?", owner.Id).Count(&remaining).Error; err != nil || remaining != 1 {
		t.Fatalf("remaining sessions=%d err=%v", remaining, err)
	}
	start := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		<-start
		done <- users.Logout(&owner, sessions[1].Token)
	}()
	go func() {
		<-start
		changed, err := peers.TransferDeviceOwner(&operator, device.Id, device.Uuid, owner.Id, target.Id)
		if err == nil && !changed {
			err = errors.New("transfer rejected during logout")
		}
		done <- err
	}()
	close(start)
	for i := 0; i < cap(done); i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := users.Logout(&owner, sessions[0].Token); err != nil {
		t.Fatal(err)
	}
	if peer := peers.FindById(device.Id); peer.UserId != target.Id {
		t.Fatalf("old logout changed transferred ownership: %+v", peer)
	}
	entries, err := peers.OwnershipAudit(1, 10)
	if err != nil || entries.Total != 2 || len(entries.Entries) != 2 {
		t.Fatalf("ownership audit = %+v, err=%v", entries, err)
	}
	entry := entries.Entries[0]
	if entry.ActorID != operator.Id || entry.DeviceID != device.Id || entry.PreviousOwnerID != owner.Id ||
		entry.NewOwnerID != target.Id || entry.Result != "success" || entry.Action != "transfer" || entry.OccurredAt == 0 {
		t.Fatalf("unexpected transfer audit: %+v", entry)
	}
}

func TestDeviceOwnershipAuditRollsBackTransferOnInsertFailure(t *testing.T) {
	setupLoginTestEnv(t, "file:ownership_audit_failure?mode=memory&cache=shared")
	admin := true
	operator := model.User{Username: "operator", IsAdmin: &admin}
	device := model.Peer{Id: "device", Uuid: "uuid"}
	for _, row := range []any{&operator, &device} {
		if err := DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	peers := &PeerService{}
	if changed, err := peers.TransferDeviceOwner(&operator, device.Id, "wrong-uuid", 0, operator.Id); changed || err != nil {
		t.Fatalf("mismatched assignment: changed=%v err=%v", changed, err)
	}
	var rejected model.PeerOwnershipAudit
	if err := DB.First(&rejected).Error; err != nil || rejected.Result != "rejected" {
		t.Fatalf("rejected assignment audit = %+v, err=%v", rejected, err)
	}
	if err := DB.Exec(`CREATE TRIGGER reject_ownership_audit BEFORE INSERT ON peer_ownership_audits BEGIN SELECT RAISE(FAIL, 'test fault'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if changed, err := peers.TransferDeviceOwner(&operator, device.Id, device.Uuid, 0, operator.Id); changed || err == nil {
		t.Fatalf("audit write failure: changed=%v err=%v", changed, err)
	}
	if stored := peers.FindById(device.Id); stored.UserId != 0 || stored.InitialClaimClosed || !stored.AllowsSelfClaim() {
		t.Fatalf("failed audit otherwise committed the ownership state: %+v", stored)
	}
}

func TestDeferredDeviceClaimRequiresUniqueLiveSessionAndCannotReplay(t *testing.T) {
	setupLoginTestEnv(t, "file:deferred_device_claim?mode=memory&cache=shared")
	admin := true
	first := model.User{Username: "first", IsAdmin: &admin}
	second := model.User{Username: "second"}
	for _, user := range []*model.User{&first, &second} {
		if err := DB.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	users, peers := &UserService{}, &PeerService{}
	for _, test := range []struct {
		id                        string
		registeredUUID            string
		revoke, expire, ambiguous bool
		wantClaim                 bool
	}{
		{id: "matching", registeredUUID: "CaseSensitive", wantClaim: true},
		{id: "mismatch", registeredUUID: "casesensitive"},
		{id: "revoked", registeredUUID: "CaseSensitive", revoke: true},
		{id: "expired", registeredUUID: "CaseSensitive", expire: true},
		{id: "ambiguous", registeredUUID: "CaseSensitive", ambiguous: true},
	} {
		t.Run(test.id, func(t *testing.T) {
			login := func(user *model.User) *model.UserToken {
				t.Helper()
				session, err := users.Login(user, &model.LoginLog{UserId: user.Id, DeviceId: test.id, Uuid: "CaseSensitive"})
				if err != nil || session.PendingClaimUntil <= time.Now().Unix() {
					t.Fatalf("failed to create a pending ticket with a live session: %v", err)
				}
				return session
			}
			session := login(&first)
			if test.ambiguous {
				login(&second)
			}
			if test.revoke {
				if err := users.Logout(&first, session.Token); err != nil {
					t.Fatal(err)
				}
			}
			if test.expire {
				if err := DB.Model(session).Update("pending_claim_until", time.Now().Add(-time.Minute).Unix()).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := peers.Create(&model.Peer{Id: test.id, Uuid: test.registeredUUID}); err != nil {
				t.Fatal(err)
			}
			if err := peers.FinalizeInitialDeviceClaim(test.id, test.registeredUUID); err != nil {
				t.Fatal(err)
			}
			if got := peers.FindById(test.id).UserId; (test.wantClaim && got != first.Id) || (!test.wantClaim && got != 0) {
				t.Fatalf("unexpected owner %d, want initial claim=%v", got, test.wantClaim)
			}
			if test.ambiguous {
				// Pending claims disagree, but an authenticated login after
				// registration may still claim this open, unowned device.
				fresh, err := users.Login(&second, &model.LoginLog{UserId: second.Id, DeviceId: test.id, Uuid: test.registeredUUID})
				if err != nil || fresh == nil || fresh.PendingClaimUntil != 0 {
					t.Fatalf("fresh login failed: %v", err)
				}
				if err := peers.FinalizeInitialDeviceClaim(test.id, test.registeredUUID); err != nil {
					t.Fatal(err)
				}
				if persisted := peers.FindById(test.id); persisted.UserId != second.Id || !persisted.InitialClaimClosed {
					t.Fatalf("pending conflicts interfered with a fresh login: %+v", persisted)
				}
			}
			if test.wantClaim {
				if changed, err := peers.TransferDeviceOwner(&first, test.id, test.registeredUUID, first.Id, 0); !changed || err != nil {
					t.Fatalf("release: changed=%v err=%v", changed, err)
				}
				if err := peers.FinalizeInitialDeviceClaim(test.id, test.registeredUUID); err != nil {
					t.Fatal(err)
				}
				if got := peers.FindById(test.id).UserId; got != 0 {
					t.Fatalf("initial ticket reclaimed an administrator-released device: %d", got)
				}
			}
		})
	}
}

func TestAdministratorReleaseRequiresAdministratorReassignment(t *testing.T) {
	setupLoginTestEnv(t, "file:released_device_requires_admin?mode=memory&cache=shared")
	admin := true
	operator := model.User{Username: "operator", IsAdmin: &admin}
	priorOwner := model.User{Username: "prior-owner"}
	newOwner := model.User{Username: "new-owner"}
	device := model.Peer{Id: "released-peer", Uuid: "SampleUUID"}
	for _, row := range []any{&operator, &priorOwner, &newOwner, &device} {
		if err := DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	users, peers := &UserService{}, &PeerService{}
	login := func(user *model.User) *model.UserToken {
		t.Helper()
		session, err := users.Login(user, &model.LoginLog{UserId: user.Id, DeviceId: device.Id, Uuid: device.Uuid})
		if err != nil || session == nil || session.Token == "" {
			t.Fatalf("login failed: %v", err)
		}
		return session
	}
	login(&priorOwner)
	if changed, err := peers.TransferDeviceOwner(&operator, device.Id, device.Uuid, priorOwner.Id, 0); !changed || err != nil {
		t.Fatalf("release: changed=%v err=%v", changed, err)
	}
	for _, account := range []*model.User{&priorOwner, &newOwner} {
		if session := login(account); session.PendingClaimUntil != 0 {
			t.Fatalf("login for %s issued a pending claim on a released device", account.Username)
		}
	}
	if changed, err := setDeviceOwner(DB, device.Id, device.Uuid, 0, priorOwner.Id, false); changed || err != nil {
		t.Fatalf("automatic update bypassed release policy: changed=%v err=%v", changed, err)
	}
	if stored := peers.FindById(device.Id); stored.UserId != 0 || stored.SelfClaimAllowed == nil || stored.AllowsSelfClaim() {
		t.Fatalf("device should remain explicitly unassigned and restricted: %+v", stored)
	}
	if changed, err := peers.TransferDeviceOwner(&operator, device.Id, device.Uuid, 0, newOwner.Id); !changed || err != nil {
		t.Fatalf("administrator reassignment: changed=%v err=%v", changed, err)
	}
	login(&priorOwner)
	if stored := peers.FindById(device.Id); stored.UserId != newOwner.Id {
		t.Fatalf("ordinary login changed administrator assignment: %+v", stored)
	}
	audit, err := peers.OwnershipAudit(1, 10)
	if err != nil || audit.Total != 2 || audit.Entries[0].Action != "assign" || audit.Entries[0].Result != "success" ||
		audit.Entries[1].Action != "release" || audit.Entries[1].Result != "success" {
		t.Fatalf("unexpected release and reassignment audit: %+v, err=%v", audit, err)
	}
}
