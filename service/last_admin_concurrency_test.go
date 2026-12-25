package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// setupLastAdminRaceEnv mirrors setupCrossDBTestEnv but also migrates every
// table UserService.Delete cascades over (user_thirds, address book collection
// rules, user tokens, peers, share records), so the REAL Delete path runs
// against the external database.
//
// Issue #39 review P1-1: ShareRecord used to be missing here. UserService.Delete
// deletes from share_records inside the same transaction, so with the table
// absent the delete failed on the missing table and rolled back — and a test
// that merely checks "delete returned an error" passed even when the last-admin
// guard was broken (the reviewer reproduced this with a SQLite simulation). All
// cascade tables must exist so that the guard — not an incidental error — is
// what rejects the operation; the tests below additionally assert the guard's
// exact error message.
func setupLastAdminRaceEnv(t *testing.T, tc crossDBCase) {
	t.Helper()
	setupCrossDBTestEnv(t, tc.dsn, tc.open(tc.dsn))
	if err := DB.AutoMigrate(&model.UserThird{}, &model.AddressBookCollectionRule{}, &model.UserToken{}, &model.Peer{}, &model.ShareRecord{}); err != nil {
		t.Fatalf("migrate delete-cascade tables: %v", err)
	}
}

// assertTestDatabase verifies the connected database name looks like a test
// database before any destructive cleanup. Issue #39 review P1-2: these tests
// wipe enabled admins to get a deterministic slate; if a concurrency DSN ever
// pointed at a production database, that would delete real administrators. Abort
// instead of cleaning a database whose name does not contain "test".
func assertTestDatabase(t *testing.T) {
	t.Helper()
	var name string
	switch DB.Dialector.Name() {
	case "mysql":
		if err := DB.Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
			t.Fatalf("read database name: %v", err)
		}
	case "postgres":
		if err := DB.Raw("SELECT current_database()").Scan(&name).Error; err != nil {
			t.Fatalf("read database name: %v", err)
		}
	default:
		t.Fatalf("unsupported dialector %q", DB.Dialector.Name())
	}
	if !strings.Contains(strings.ToLower(name), "test") {
		t.Fatalf("refusing to clean admins on non-test database %q: the concurrency DSNs must point at test databases", name)
	}
}

// cleanEnabledAdmins removes leftover ENABLED admins so a race starts from a
// deterministic two-admin slate. The test database persists across runs and the
// guard keeps a previous run's surviving admin from being deleted; a leftover
// enabled admin would break both the lock count and the "becomes the last
// admin" premise. Other leftover rows (non-admin users with peers, etc.) are
// FK-referenced and do not affect these tests, so they are left alone.
func cleanEnabledAdmins(t *testing.T) {
	t.Helper()
	assertTestDatabase(t)
	if err := DB.Where("is_admin = ? AND status = ?", true, model.COMMON_STATUS_ENABLE).Delete(&model.User{}).Error; err != nil {
		t.Fatalf("clean enabled-admin slate: %v", err)
	}
}

// lockEnabledAdminsForTest opens a second connection and locks ALL enabled
// admins (replicating lockedEnabledAdminIDs) WITHOUT committing — the
// "concurrent admin operation in progress" the guard must serialize against.
// The caller performs the competing change on tx and commits it.
func lockEnabledAdminsForTest(t *testing.T, tc crossDBCase) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(tc.open(tc.dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open competing connection: %v", err)
	}
	sqlConn, err := conn.DB()
	if err != nil {
		t.Fatalf("competing db handle: %v", err)
	}
	t.Cleanup(func() { sqlConn.Close() })
	tx := conn.Begin()
	if tx.Error != nil {
		t.Fatalf("competing begin: %v", tx.Error)
	}
	var locked []model.User
	if err := tx.Model(&model.User{}).
		Where("is_admin = ? AND status = ?", true, model.COMMON_STATUS_ENABLE).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Find(&locked).Error; err != nil {
		t.Fatalf("competing lock: %v", err)
	}
	if len(locked) != 2 {
		t.Fatalf("competing tx locked %d enabled admins, want 2", len(locked))
	}
	return tx
}

// createTwoEnabledAdmins creates the two enabled admins every race needs.
func createTwoEnabledAdmins(t *testing.T, prefix string) (model.User, model.User) {
	t.Helper()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	admin := true
	a := model.User{Username: prefix + "-a-" + suffix, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	b := model.User{Username: prefix + "-b-" + suffix, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	return a, b
}

// TestLastAdminDeleteRaceDualConnection verifies Issue #38-11 on MySQL/PG: the
// last-admin guard locks ALL enabled admins (SELECT ... FOR UPDATE) inside the
// delete transaction, so concurrent deletions serialize. A delete that waits
// behind another admin's deletion re-checks under the lock and is REJECTED with
// the guard's own error once it becomes the last enabled admin — at least one
// valid admin always remains. Without the lock, two concurrent deletes could
// each see the other and both succeed, leaving zero admins. (SQLite serializes
// writers natively; last_admin_test.go covers the guard logic there.)
func TestLastAdminDeleteRaceDualConnection(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			setupLastAdminRaceEnv(t, tc)
			cleanEnabledAdmins(t)
			a, b := createTwoEnabledAdmins(t, "race-admin")
			tx2 := lockEnabledAdminsForTest(t, tc)

			// The main connection's delete of A must BLOCK on the lock.
			us := &UserService{}
			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- us.Delete(&model.User{IdModel: model.IdModel{Id: a.Id}})
			}()
			select {
			case err := <-deleteDone:
				t.Fatalf("delete returned before the competing tx committed: %v", err)
			case <-time.After(300 * time.Millisecond):
				// good — blocked on the lock
			}

			// Connection 2 deletes B and commits (releasing the lock).
			if err := tx2.Delete(&model.User{IdModel: model.IdModel{Id: b.Id}}).Error; err != nil {
				t.Fatalf("competing delete of B: %v", err)
			}
			if err := tx2.Commit().Error; err != nil {
				t.Fatalf("competing commit: %v", err)
			}

			// The blocked delete of A now proceeds: it re-locks the enabled admins
			// (only A remains) and must be rejected by the guard itself. Issue #39
			// review P1-1: assert the guard's exact error — a bare "err != nil"
			// would also pass on incidental failures (e.g. a missing table rolling
			// the transaction back), masking a broken guard.
			select {
			case err := <-deleteDone:
				if err == nil {
					t.Fatal("delete of A succeeded although it became the last enabled admin")
				}
				if !strings.Contains(err.Error(), "last admin user cannot be deleted") {
					t.Fatalf("delete of A was rejected by an unexpected error, not the last-admin guard: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("delete did not return after the competing tx committed")
			}

			// At least one valid admin remains: A still exists, B is gone.
			var aCnt, bCnt int64
			if err := DB.Model(&model.User{}).Where("id = ?", a.Id).Count(&aCnt).Error; err != nil {
				t.Fatal(err)
			}
			if err := DB.Model(&model.User{}).Where("id = ?", b.Id).Count(&bCnt).Error; err != nil {
				t.Fatal(err)
			}
			if aCnt != 1 {
				t.Fatalf("admin A was removed although it was the last enabled admin (aCnt=%d)", aCnt)
			}
			if bCnt != 0 {
				t.Fatalf("admin B still present after the competing delete (bCnt=%d)", bCnt)
			}
		})
	}
}

// TestLastAdminDemoteOrDisableRaceDualConnection covers Issue #39 review P2:
// the same guard serializes concurrent DEMOTION and DISABLEMENT (not just
// deletion). Both operations share one guard branch in UserService.Update
// (demoting || disabling), and both are raced here on MySQL and PostgreSQL:
// while a competing transaction holds the admin-row locks, the main connection's
// demote/disable blocks; after the competing change removes admin B from the
// enabled set, the blocked operation re-checks under the lock and is rejected
// because A has become the last enabled admin.
func TestLastAdminDemoteOrDisableRaceDualConnection(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name+"/demote", func(t *testing.T) {
			runAdminUpdateRace(t, tc, "demote")
		})
		t.Run(tc.name+"/disable", func(t *testing.T) {
			runAdminUpdateRace(t, tc, "disable")
		})
	}
}

// runAdminUpdateRace races a demote or disable of admin A against a competing
// transaction that removes admin B from the enabled-admin set. op selects the
// main connection's operation: "demote" (competing change disables B) or
// "disable" (competing change demotes B).
func runAdminUpdateRace(t *testing.T, tc crossDBCase, op string) {
	t.Helper()
	setupLastAdminRaceEnv(t, tc)
	cleanEnabledAdmins(t)
	a, b := createTwoEnabledAdmins(t, "update-race")
	tx2 := lockEnabledAdminsForTest(t, tc)

	off := false
	us := &UserService{}
	done := make(chan error, 1)
	go func() {
		if op == "demote" {
			done <- us.Update(&model.User{IdModel: model.IdModel{Id: a.Id}, IsAdmin: &off})
		} else {
			done <- us.Update(&model.User{IdModel: model.IdModel{Id: a.Id}, Status: model.COMMON_STATUS_DISABLED})
		}
	}()
	select {
	case err := <-done:
		t.Fatalf("%s returned before the competing tx committed: %v", op, err)
	case <-time.After(300 * time.Millisecond):
		// good — blocked on the lock
	}

	// The competing transaction removes B from the enabled-admin set, then
	// commits (releasing the lock).
	var compErr error
	if op == "demote" {
		compErr = tx2.Model(&model.User{}).Where("id = ?", b.Id).Update("status", model.COMMON_STATUS_DISABLED).Error
	} else {
		compErr = tx2.Model(&model.User{}).Where("id = ?", b.Id).Update("is_admin", false).Error
	}
	if compErr != nil {
		t.Fatalf("competing change of B: %v", compErr)
	}
	if err := tx2.Commit().Error; err != nil {
		t.Fatalf("competing commit: %v", err)
	}

	// The blocked operation now proceeds: it re-locks the enabled admins (only A
	// remains) and must be rejected by the guard itself (exact message, P1-1).
	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("%s of A succeeded although it became the last enabled admin", op)
		}
		if !strings.Contains(err.Error(), "last admin user cannot be disabled or demoted") {
			t.Fatalf("%s of A was rejected by an unexpected error, not the last-admin guard: %v", op, err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("%s did not return after the competing tx committed", op)
	}

	// A is still an enabled admin.
	var storedA model.User
	if err := DB.First(&storedA, a.Id).Error; err != nil {
		t.Fatal(err)
	}
	if storedA.IsAdmin == nil || !*storedA.IsAdmin || storedA.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("admin A was %sd although it was the last enabled admin: %+v", op, storedA)
	}
}
