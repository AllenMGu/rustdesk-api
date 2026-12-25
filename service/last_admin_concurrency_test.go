package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// setupLastAdminRaceEnv mirrors setupCrossDBTestEnv but also migrates the tables
// UserService.Delete cascades over (user_thirds, collection rules, user tokens,
// peers), so the REAL Delete path runs against the external database.
func setupLastAdminRaceEnv(t *testing.T, tc crossDBCase) {
	t.Helper()
	setupCrossDBTestEnv(t, tc.dsn, tc.open(tc.dsn))
	if err := DB.AutoMigrate(&model.UserThird{}, &model.AddressBookCollectionRule{}, &model.UserToken{}, &model.Peer{}); err != nil {
		t.Fatalf("migrate delete-cascade tables: %v", err)
	}
}

// TestLastAdminDeleteRaceDualConnection verifies Issue #38-11 on MySQL/PG: the
// last-admin guard locks ALL enabled admins (SELECT ... FOR UPDATE) inside the
// delete transaction, so concurrent deletions serialize. A delete that waits
// behind another admin's deletion re-checks under the lock and is REJECTED once
// it becomes the last enabled admin — at least one valid admin always remains.
// Without the lock, two concurrent deletes could each see the other and both
// succeed, leaving zero admins. (SQLite serializes writers natively; the existing
// last_admin_test.go covers the guard logic there.)
func TestLastAdminDeleteRaceDualConnection(t *testing.T) {
	for _, tc := range crossDBCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			setupLastAdminRaceEnv(t, tc)
			// The test database persists across runs, and the last-admin guard keeps
			// the previous run's surviving admin from being deleted. Remove leftover
			// ENABLED admins only (the interference): a leftover enabled admin breaks
			// both the lock count and the "becomes the last admin" premise. Other
			// leftover rows (non-admin users with peers, etc.) are FK-referenced and
			// do not affect this test, so they are left alone.
			if err := DB.Where("is_admin = ? AND status = ?", true, model.COMMON_STATUS_ENABLE).Delete(&model.User{}).Error; err != nil {
				t.Fatalf("clean enabled-admin slate: %v", err)
			}
			suffix := fmt.Sprintf("%d", time.Now().UnixNano())
			admin := true
			a := model.User{Username: "race-admin-a-" + suffix, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
			b := model.User{Username: "race-admin-b-" + suffix, AuthSource: model.AuthSourceLocal, IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
			if err := DB.Create(&a).Error; err != nil {
				t.Fatal(err)
			}
			if err := DB.Create(&b).Error; err != nil {
				t.Fatal(err)
			}

			// Connection 2 begins a transaction and locks ALL enabled admins
			// (replicating lockedEnabledAdminIDs) WITHOUT committing — the
			// "concurrent deletion in progress" holding the lock.
			conn2, err := gorm.Open(tc.open(tc.dsn), &gorm.Config{})
			if err != nil {
				t.Fatalf("open competing connection: %v", err)
			}
			sql2, err := conn2.DB()
			if err != nil {
				t.Fatalf("competing db handle: %v", err)
			}
			defer sql2.Close()
			tx2 := conn2.Begin()
			if tx2.Error != nil {
				t.Fatalf("competing begin: %v", tx2.Error)
			}
			var lockedAdmins []model.User
			if err := tx2.Model(&model.User{}).
				Where("is_admin = ? AND status = ?", true, model.COMMON_STATUS_ENABLE).
				Clauses(clause.Locking{Strength: "UPDATE"}).
				Find(&lockedAdmins).Error; err != nil {
				t.Fatalf("competing lock: %v", err)
			}
			if len(lockedAdmins) != 2 {
				t.Fatalf("competing tx locked %d enabled admins, want 2", len(lockedAdmins))
			}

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
			// (only A remains), sees no other, and must be REJECTED (last admin).
			select {
			case err := <-deleteDone:
				if err == nil {
					t.Fatal("delete of A succeeded although it became the last enabled admin")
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
