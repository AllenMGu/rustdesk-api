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

// allowedTestDatabases is the exact allowlist of database names the last-admin
// race tests may run against. The check is an EXACT match, not a substring:
// PR #39 review showed a loose `strings.Contains(name, "test")` accepted names
// such as "rustdesk_latest" (its tail is literally "test") and
// "rustdesk_test_shared", which are not dedicated test databases. Only the
// dedicated concurrency test database is allowed; extend this set deliberately
// if another dedicated test database is introduced.
var allowedTestDatabases = map[string]struct{}{
	"rustdesk_concurrency_test": {},
}

// raceAdminUsernamePrefixes are the username prefixes this test family gives the
// admins it creates. Cleanup is scoped to these prefixes so the test never
// deletes administrators it did not create (PR #39 review P1).
var raceAdminUsernamePrefixes = []string{"race-admin-", "update-race-"}

// assertDedicatedTestDatabase opens a short-lived probe connection and verifies
// the target database is a dedicated test database BEFORE any migration or write
// runs. PR #39 review P1: the check used to run after AutoMigrate, so a misrouted
// DSN would already have been migrated/written by the time it was caught.
func assertDedicatedTestDatabase(t *testing.T, tc crossDBCase) {
	t.Helper()
	probe, err := gorm.Open(tc.open(tc.dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open probe connection: %v", err)
	}
	probeSQL, err := probe.DB()
	if err != nil {
		t.Fatalf("probe db handle: %v", err)
	}
	defer probeSQL.Close()
	var name string
	switch probe.Dialector.Name() {
	case "mysql":
		if err := probe.Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
			t.Fatalf("read database name: %v", err)
		}
	case "postgres":
		if err := probe.Raw("SELECT current_database()").Scan(&name).Error; err != nil {
			t.Fatalf("read database name: %v", err)
		}
	default:
		t.Fatalf("unsupported dialector %q", probe.Dialector.Name())
	}
	if _, ok := allowedTestDatabases[name]; !ok {
		t.Fatalf("refusing to run last-admin race tests against database %q: not a dedicated test database (allowed: rustdesk_concurrency_test)", name)
	}
}

// setupLastAdminRaceEnv verifies the target database is a dedicated test DB
// FIRST, then migrates the tables UserService.Delete cascades over (user_thirds,
// address book collection rules, user tokens, peers, share records) so the REAL
// Delete path runs against the external database.
//
// Issue #39 review P1-1 (earlier round): ShareRecord used to be missing — the
// delete transaction failed on the missing table and rolled back, so a test that
// merely checked "delete returned an error" passed even with a broken guard. All
// cascade tables must exist so the guard — not an incidental error — rejects the
// operation; the tests assert the guard's exact error message.
func setupLastAdminRaceEnv(t *testing.T, tc crossDBCase) {
	t.Helper()
	assertDedicatedTestDatabase(t, tc) // before any migrate/write
	setupCrossDBTestEnv(t, tc.dsn, tc.open(tc.dsn))
	if err := DB.AutoMigrate(&model.UserThird{}, &model.AddressBookCollectionRule{}, &model.UserToken{}, &model.Peer{}, &model.ShareRecord{}); err != nil {
		t.Fatalf("migrate delete-cascade tables: %v", err)
	}
}

// cleanRaceTestAdmins deletes ONLY the administrators this test family created
// (matched by the test's own username prefixes), including leftovers from a
// previous or crashed run. It never deletes administrators created by other
// tests, migrations, or humans. PR #39 review P1: the old cleanup deleted ALL
// enabled admins, which was unsafe on any database it was not meant to touch;
// a dedicated per-run database was considered but rejected because it requires
// CREATE/DROP DATABASE privileges that not every concurrency DSN user holds,
// while prefix-scoped cleanup achieves the same "touch only what this test
// created" guarantee with no extra privileges.
func cleanRaceTestAdmins(t *testing.T) {
	t.Helper()
	conds := make([]string, 0, len(raceAdminUsernamePrefixes))
	args := make([]any, 0, len(raceAdminUsernamePrefixes))
	for _, p := range raceAdminUsernamePrefixes {
		conds = append(conds, "username LIKE ?")
		args = append(args, p+"%")
	}
	if err := DB.Where(strings.Join(conds, " OR "), args...).Delete(&model.User{}).Error; err != nil {
		t.Fatalf("clean race-test admins: %v", err)
	}
}

// lockEnabledAdminsForTest opens a second connection and locks ALL enabled
// admins (replicating lockedEnabledAdminIDs) WITHOUT committing — the
// "concurrent admin operation in progress" the guard must serialize against.
// The competing transaction is rolled back on abnormal test exit (PR #39 review:
// rollback cleanup when a transaction exits abnormally) so it can never hold the
// admin-row locks past the test.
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
	tx := conn.Begin()
	if tx.Error != nil {
		t.Fatalf("competing begin: %v", tx.Error)
	}
	t.Cleanup(func() {
		_ = tx.Rollback().Error // no-op (error ignored) if the test already committed
		sqlConn.Close()
	})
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

// createTwoEnabledAdmins creates the two enabled admins every race needs and
// registers cleanup that removes them (by id) even if the test fails, so no
// state is left behind for the next run.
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
	t.Cleanup(func() {
		DB.Where("id IN ?", []uint{a.Id, b.Id}).Delete(&model.User{})
	})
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
			cleanRaceTestAdmins(t)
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
	cleanRaceTestAdmins(t)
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
