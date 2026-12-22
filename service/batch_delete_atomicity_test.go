package service

import (
	"errors"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestDeleteTagsByNameInTxIsAtomic 回归 Issue #30 复审 3d77c1f8 #22：标签批量
// 删除是全成功契约——首条成功、第二条失败时整批回滚，不留下"部分标签已删除"的
// 状态；移除故障后批量删除成功。缺失标签返回 ErrTagNotFound 且不删除任何项。
func TestDeleteTagsByNameInTxIsAtomic(t *testing.T) {
	setupABSycTestEnv(t, "file:delete_tags_atomic?mode=memory&cache=shared")
	user := model.User{Username: "tag-del-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag-a", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag-b", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	ts := &TagService{}
	// 缺失标签：ErrTagNotFound，且不删除任何项。
	if err := ts.DeleteTagsByNameInTx(user.Id, 0, []string{"tag-a", "nonexistent"}); !errors.Is(err, ErrTagNotFound) {
		t.Fatalf("err = %v, want ErrTagNotFound", err)
	}
	if names := fetchTagNames(t, user.Id); !equalStringSlices(names, []string{"tag-a", "tag-b"}) {
		t.Fatalf("tags = %v, want both preserved on not-found", names)
	}
	// 注入第二条（tag-b）删除失败 → 整批回滚，tag-a 也保留。
	if err := DB.Exec("CREATE TRIGGER reject_tag_b BEFORE DELETE ON tags WHEN OLD.name = 'tag-b' BEGIN SELECT RAISE(ABORT, 'rejected'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := ts.DeleteTagsByNameInTx(user.Id, 0, []string{"tag-a", "tag-b"}); err == nil {
		t.Fatal("batch delete must fail when the second tag delete errors")
	}
	if names := fetchTagNames(t, user.Id); !equalStringSlices(names, []string{"tag-a", "tag-b"}) {
		t.Fatalf("tags = %v, want both preserved (rollback of the first delete)", names)
	}
	// 移除故障后批量删除成功。
	if err := DB.Exec("DROP TRIGGER reject_tag_b").Error; err != nil {
		t.Fatal(err)
	}
	if err := ts.DeleteTagsByNameInTx(user.Id, 0, []string{"tag-a", "tag-b"}); err != nil {
		t.Fatalf("batch delete after repair: %v", err)
	}
	if names := fetchTagNames(t, user.Id); len(names) != 0 {
		t.Fatalf("tags = %v, want none (both deleted)", names)
	}
}

// TestDeleteByIdsInTxIsAtomic 回归 Issue #30 复审 3d77c1f8 #22：设备批量删除是
// 全成功契约——首条成功、第二条失败时整批回滚；移除故障后成功。缺失条目返回
// ErrAddressBookNotFound 且不删除任何项。
func TestDeleteByIdsInTxIsAtomic(t *testing.T) {
	setupABSycTestEnv(t, "file:delete_abs_atomic?mode=memory&cache=shared")
	user := model.User{Username: "ab-del-user", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "ab-a", UserId: user.Id, CollectionId: 0, Username: "a", Hostname: "ha"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "ab-b", UserId: user.Id, CollectionId: 0, Username: "b", Hostname: "hb"}).Error; err != nil {
		t.Fatal(err)
	}
	as := &AddressBookService{}
	// 缺失条目：ErrAddressBookNotFound，且不删除任何项。
	if err := as.DeleteByIdsInTx(user.Id, 0, []string{"ab-a", "nonexistent"}); !errors.Is(err, ErrAddressBookNotFound) {
		t.Fatalf("err = %v, want ErrAddressBookNotFound", err)
	}
	if ids := fetchIDSet(t, user.Id); !equalStringSlices(ids, []string{"ab-a", "ab-b"}) {
		t.Fatalf("ids = %v, want both preserved on not-found", ids)
	}
	// 注入第二条（ab-b）删除失败 → 整批回滚，ab-a 也保留。
	if err := DB.Exec("CREATE TRIGGER reject_ab_b BEFORE DELETE ON address_books WHEN OLD.id = 'ab-b' BEGIN SELECT RAISE(ABORT, 'rejected'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := as.DeleteByIdsInTx(user.Id, 0, []string{"ab-a", "ab-b"}); err == nil {
		t.Fatal("batch delete must fail when the second entry delete errors")
	}
	if ids := fetchIDSet(t, user.Id); !equalStringSlices(ids, []string{"ab-a", "ab-b"}) {
		t.Fatalf("ids = %v, want both preserved (rollback of the first delete)", ids)
	}
	// 移除故障后批量删除成功。
	if err := DB.Exec("DROP TRIGGER reject_ab_b").Error; err != nil {
		t.Fatal(err)
	}
	if err := as.DeleteByIdsInTx(user.Id, 0, []string{"ab-a", "ab-b"}); err != nil {
		t.Fatalf("batch delete after repair: %v", err)
	}
	if ids := fetchIDSet(t, user.Id); len(ids) != 0 {
		t.Fatalf("ids = %v, want none (both deleted)", ids)
	}
}
