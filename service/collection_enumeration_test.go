package service

import (
	"fmt"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

// TestListAllCollectionsByUserIdEnumeratesBeyondFirstPage 回归 Issue #30 复审
// 3d77c1f8 #19：自有集合枚举必须按集合主键稳定分页返回**全部**集合——旧的
// ListCollectionByUserId 只取单页 100 条，第 101 个及以后会被静默省略。用 101
// 个集合验证：无遗漏、无重复，且不混入其他用户的集合。
func TestListAllCollectionsByUserIdEnumeratesBeyondFirstPage(t *testing.T) {
	setupABSycTestEnv(t, "file:list_all_collections?mode=memory&cache=shared")
	if err := DB.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "owner", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	other := model.User{Username: "other", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	// 101 个集合（超过旧的单页 100 上限）+ 其他用户的 1 个。
	const total = 101
	collections := make([]*model.AddressBookCollection, 0, total+1)
	for i := 0; i < total; i++ {
		collections = append(collections, &model.AddressBookCollection{
			UserId: user.Id, Name: fmt.Sprintf("coll-%03d", i),
		})
	}
	collections = append(collections, &model.AddressBookCollection{UserId: other.Id, Name: "other-coll"})
	if err := DB.CreateInBatches(collections, 50).Error; err != nil {
		t.Fatal(err)
	}
	got, enumErr := (&AddressBookService{}).ListAllCollectionsByUserId(user.Id)
	if enumErr != nil {
		t.Fatalf("ListAllCollectionsByUserId: %v", enumErr)
	}
	if len(got) != total {
		t.Fatalf("enumerated %d collections, want %d (no omission beyond the first page)", len(got), total)
	}
	seen := map[uint]bool{}
	for _, c := range got {
		if c.UserId != user.Id {
			t.Fatalf("foreign collection leaked into enumeration: %+v", c)
		}
		if seen[c.Id] {
			t.Fatalf("duplicate collection in enumeration: id=%d", c.Id)
		}
		seen[c.Id] = true
	}
	// 对照：旧的单页方法仍只返回 100 条（说明为何需要全量枚举）。
	old := (&AddressBookService{}).ListCollectionByUserId(user.Id)
	if len(old.AddressBookCollection) != 100 {
		t.Fatalf("old ListCollectionByUserId returned %d, want 100 (single page)", len(old.AddressBookCollection))
	}
}
