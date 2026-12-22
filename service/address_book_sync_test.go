package service

import (
	"fmt"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

func setupABSycTestEnv(t *testing.T, dsn string) {
	t.Helper()
	setupLoginTestEnv(t, dsn)
	if err := DB.AutoMigrate(&model.AddressBook{}, &model.Tag{}); err != nil {
		t.Fatal(err)
	}
}

// fetchIDSet 返回用户默认集合的全部设备 id（排序），用于核对写回前后的集合。
func fetchIDSet(t *testing.T, userId uint) []string {
	t.Helper()
	var books []model.AddressBook
	if err := DB.Where("user_id = ? AND collection_id = 0", userId).
		Order("id ASC").Find(&books).Error; err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(books))
	for _, b := range books {
		ids = append(ids, b.Id)
	}
	return ids
}

// fetchTagNames 返回用户默认集合的全部标签名（排序），用于核对写回前后的标签集合。
func fetchTagNames(t *testing.T, userId uint) []string {
	t.Helper()
	var tags []model.Tag
	if err := DB.Where("user_id = ? AND collection_id = 0", userId).
		Order("name ASC").Find(&tags).Error; err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(tags))
	for _, tg := range tags {
		names = append(names, tg.Name)
	}
	return names
}

// equalStringSlices 比较两个有序字符串切片。
func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestLegacyAddressBookSyncWriteBackIsUpsertOnly 回归 Issue #30 复审 81c086ca
// （方案 A）：旧版写回为"仅 upsert"——载荷中存在的设备/标签被新增或更新，载荷中
// **缺席**的设备/标签一律保留、绝不删除。这是取代"按缺项推断删除"的根本保证：
// 任何客户端未读到（被截断、或读取后由他人新增）的行都不会被误删。
func TestLegacyAddressBookSyncWriteBackIsUpsertOnly(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_upsert_only?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"peer-keep", "peer-update", "peer-gone"} {
		if err := DB.Create(&model.AddressBook{
			Id: id, UserId: user.Id, CollectionId: 0,
			Username: "old-" + id, Hostname: "host-" + id, Platform: "Windows",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t-keep", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t-update", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t-gone", Color: 3}).Error; err != nil {
		t.Fatal(err)
	}
	// 载荷：更新 peer-update、新增 peer-new；缺席 peer-keep / peer-gone。
	// 标签：更新 t-update、新增 t-new；缺席 t-keep / t-gone。
	payload := []*model.AddressBook{
		{Id: "peer-update", Username: "new-update", Hostname: "host-update", Platform: "Windows"},
		{Id: "peer-new", Username: "new-n", Hostname: "host-n", Platform: "Windows"},
	}
	if err := (&AddressBookService{}).UpdateAddressBookAndTags(payload, user.Id, map[string]uint{
		"t-update": 20, "t-new": 30,
	}); err != nil {
		t.Fatal(err)
	}
	// 设备：缺席的行保留；更新的行生效；新增的行落库。
	ids := fetchIDSet(t, user.Id)
	if !equalStringSlices(ids, []string{"peer-gone", "peer-keep", "peer-new", "peer-update"}) {
		t.Fatalf("device set = %v, want [peer-gone peer-keep peer-new peer-update] (absent rows preserved)", ids)
	}
	var peerUpdate model.AddressBook
	if err := DB.Where("user_id = ? AND id = ?", user.Id, "peer-update").First(&peerUpdate).Error; err != nil {
		t.Fatal(err)
	}
	if peerUpdate.Username != "new-update" {
		t.Fatalf("peer-update username = %q, want new-update", peerUpdate.Username)
	}
	// 标签：缺席的标签保留；更新的标签生效；新增的标签落库。
	names := fetchTagNames(t, user.Id)
	if !equalStringSlices(names, []string{"t-gone", "t-keep", "t-new", "t-update"}) {
		t.Fatalf("tag set = %v, want [t-gone t-keep t-new t-update] (absent tags preserved)", names)
	}
	var tUpdate model.Tag
	if err := DB.Where("user_id = ? AND name = ?", user.Id, "t-update").First(&tUpdate).Error; err != nil {
		t.Fatal(err)
	}
	if tUpdate.Color != 20 {
		t.Fatalf("t-update color = %d, want 20", tUpdate.Color)
	}
}

// TestLegacyAddressBookSyncNeverMisdeletesTruncatedOrAbsentRows 覆盖复审的误删
// 场景：1,001 台设备，客户端读取前 1,000 台、在载荷中"删除"其中一台后回传。
// 旧逻辑会误删第 1,001 台（从未读到）或被"删除"的行；仅 upsert 下全部保留。
func TestLegacyAddressBookSyncNeverMisdeletesTruncatedOrAbsentRows(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_never_misdelete?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	total := LegacyAddressBookSyncLimit + 1 // 1001
	books := make([]*model.AddressBook, 0, total)
	for i := 0; i < total; i++ {
		books = append(books, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), UserId: user.Id, CollectionId: 0,
			Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	if err := DB.CreateInBatches(books, 500).Error; err != nil {
		t.Fatal(err)
	}
	// 载荷 = 前 1,000 台减去 peer-500（模拟"删除"一条 + 截断：peer-1000 从未读到）。
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		if i == 500 {
			continue
		}
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	if err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != int64(total) {
		t.Fatalf("rows after sync = %d, want %d (upsert-only never deletes)", count, total)
	}
	ids := fetchIDSet(t, user.Id)
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	if !set["peer-500"] {
		t.Fatal("peer-500 (absent from payload) must be preserved — deletions are not inferred")
	}
	if !set["peer-1000"] {
		t.Fatal("peer-1000 (truncated, never read by the client) must be preserved")
	}
}

// TestLegacyAddressBookSyncRetryIsIdempotent 验证同一载荷原样重试幂等：upsert
// 重复执行结果一致，不产生重复行，也不误删缺席行。
func TestLegacyAddressBookSyncRetryIsIdempotent(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_retry_idempotent?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-a", UserId: user.Id, CollectionId: 0, Username: "a", Hostname: "ha", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-b", UserId: user.Id, CollectionId: 0, Username: "b", Hostname: "hb", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	payload := []*model.AddressBook{
		{Id: "peer-a", Username: "a-updated", Hostname: "ha", Platform: "Windows"},
		{Id: "peer-new", Username: "n", Hostname: "hn", Platform: "Windows"},
	}
	svc := &AddressBookService{}
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	idsAfterFirst := fetchIDSet(t, user.Id)
	// 原样重试。
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	idsAfterRetry := fetchIDSet(t, user.Id)
	if !equalStringSlices(idsAfterFirst, idsAfterRetry) {
		t.Fatalf("device set changed after retry:\n first = %v\n retry = %v", idsAfterFirst, idsAfterRetry)
	}
	if !equalStringSlices(idsAfterRetry, []string{"peer-a", "peer-b", "peer-new"}) {
		t.Fatalf("device set = %v, want [peer-a peer-b peer-new]", idsAfterRetry)
	}
	var newCount int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ? AND id = ?", user.Id, "peer-new").Count(&newCount).Error; err != nil {
		t.Fatal(err)
	}
	if newCount != 1 {
		t.Fatalf("peer-new count = %d, want 1 (retry must not duplicate)", newCount)
	}
}

// TestLegacyAddressBookSyncIsolatedToDefaultCollection 回归 Issue #30 12 + 方案 A：
// 旧版 /ab 同步只作用于默认集合（cid=0）；自定义集合的设备与标签不受读取、
// 修改、移动影响；客户端载荷中的 collection_id / row_id 越权字段不生效；
// 缺席行保留（不推断删除）。
func TestLegacyAddressBookSyncIsolatedToDefaultCollection(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_isolation?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-a", UserId: user.Id, CollectionId: 0, Username: "old-a", Hostname: "host-a", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-b", UserId: user.Id, CollectionId: 0, Username: "old-b", Hostname: "host-b", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-c", UserId: user.Id, CollectionId: 7, Username: "custom-c", Hostname: "host-c", Platform: "Linux"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag1", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag2", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 7, Name: "tagX", Color: 9}).Error; err != nil {
		t.Fatal(err)
	}
	// 载荷携带越权的 collection_id=99 与 row_id=777；缺席 peer-b。
	payload := []*model.AddressBook{
		{Id: "peer-a", Username: "new-a", Hostname: "host-a", Platform: "Windows", CollectionId: 99},
		{Id: "peer-new", Username: "new-n", Hostname: "host-n", Platform: "Windows", CollectionId: 99, RowId: 777},
	}
	if err := (&AddressBookService{}).UpdateAddressBookAndTags(payload, user.Id, map[string]uint{"tag1": 5}); err != nil {
		t.Fatal(err)
	}
	var books []model.AddressBook
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&books).Error; err != nil {
		t.Fatal(err)
	}
	byID := map[string]model.AddressBook{}
	for _, b := range books {
		byID[b.Id] = b
	}
	if len(books) != 4 {
		t.Fatalf("expected 4 address book rows (peer-a, peer-b, peer-new, peer-c), got %d: %+v", len(books), books)
	}
	if b := byID["peer-a"]; b.Username != "new-a" || b.CollectionId != 0 {
		t.Fatalf("peer-a not correctly synced into the default collection: %+v", b)
	}
	if _, ok := byID["peer-b"]; !ok {
		t.Fatal("peer-b (absent from payload) must be preserved — deletions are not inferred")
	}
	if b := byID["peer-c"]; b.Username != "custom-c" || b.CollectionId != 7 {
		t.Fatalf("custom collection row was modified by the legacy sync: %+v", b)
	}
	if b := byID["peer-new"]; b.CollectionId != 0 || b.RowId == 777 {
		t.Fatalf("peer-new not isolated to the default collection or kept the client row_id: %+v", b)
	}
	var tags []model.Tag
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&tags).Error; err != nil {
		t.Fatal(err)
	}
	if len(tags) != 3 {
		t.Fatalf("expected 3 tag rows (tag1, tag2, tagX), got %d: %+v", len(tags), tags)
	}
	for _, tag := range tags {
		switch tag.Name {
		case "tag1":
			if tag.Color != 5 || tag.CollectionId != 0 {
				t.Fatalf("tag1 not synced correctly: %+v", tag)
			}
		case "tag2":
			if tag.CollectionId != 0 {
				t.Fatalf("tag2 (absent from payload) must be preserved: %+v", tag)
			}
		case "tagX":
			if tag.Color != 9 || tag.CollectionId != 7 {
				t.Fatalf("custom collection tag was modified by the legacy sync: %+v", tag)
			}
		default:
			t.Fatalf("unexpected tag survived the sync: %+v", tag)
		}
	}
}

// TestLegacyAddressBookSyncDoesNotTouchOtherUsers 验证同步按用户隔离：其他用户
// 的默认集合行不受影响。
func TestLegacyAddressBookSyncDoesNotTouchOtherUsers(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_user_isolation?mode=memory&cache=shared")
	alice := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	bob := model.User{Username: "bob", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&alice).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&bob).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "bob-peer", UserId: bob.Id, CollectionId: 0, Username: "b", Hostname: "h", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	// alice 回传自己的载荷（含新增），不得触及 bob 的行。
	payload := []*model.AddressBook{
		{Id: "alice-peer", Username: "a", Hostname: "ha", Platform: "Windows"},
	}
	if err := (&AddressBookService{}).UpdateAddressBook(payload, alice.Id); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("id = ?", "bob-peer").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("another user's address book row was affected by the sync")
	}
}

// TestLegacyAddressBookSyncAtomicRollbackOnTagFailure 回归 Issue #30 复审 P1-4：
// UpAb 的地址簿与标签共用同一事务——标签写入失败时地址簿变更整体回滚，不出现
// "设备已落库、标签失败"的部分提交。
func TestLegacyAddressBookSyncAtomicRollbackOnTagFailure(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_atomic?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-existing", UserId: user.Id, CollectionId: 0, Username: "orig-a", Hostname: "host-a", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	// 注入标签写入失败：tags 表任何 INSERT 都中止。
	if err := DB.Exec("CREATE TRIGGER fail_tag_insert BEFORE INSERT ON tags BEGIN SELECT RAISE(ABORT, 'tag write failure'); END").Error; err != nil {
		t.Fatal(err)
	}
	payload := []*model.AddressBook{
		{Id: "peer-existing", Username: "updated-a", Hostname: "host-a", Platform: "Windows"},
		{Id: "peer-new", Username: "new-n", Hostname: "host-n", Platform: "Windows"},
	}
	// 新增标签会触发注入的失败。
	if err := (&AddressBookService{}).UpdateAddressBookAndTags(payload, user.Id, map[string]uint{"tag-new": 6}); err == nil {
		t.Fatal("expected the tag write failure to propagate")
	}
	// 整体回滚：peer-existing 保持原用户名，peer-new 未被创建。
	var books []model.AddressBook
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&books).Error; err != nil {
		t.Fatal(err)
	}
	if len(books) != 1 || books[0].Id != "peer-existing" || books[0].Username != "orig-a" {
		t.Fatalf("address book changes were not rolled back: %+v", books)
	}
}

// TestLegacyAddressBookSyncTagsAreUpsertOnly 回归 Issue #30 复审 81c086ca P1-2 +
// 标签截断：标签写回为"仅 upsert"——
//   - 截断：1,001 个标签读取前 1,000 个并原样回传，第 1,001 个（从未读到）保留；
//   - 同名重建（P1-2）：标签 T 被删除后以同名重建（新 ID），旧请求的载荷即使
//     不含 T 也不会删除它——不再按名称推断删除，重建记录安全。
func TestLegacyAddressBookSyncTagsAreUpsertOnly(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_tags_upsert?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 截断场景：1,001 个标签。
	total := 1001
	tags := make([]*model.Tag, 0, total)
	for i := 0; i < total; i++ {
		tags = append(tags, &model.Tag{
			UserId: user.Id, CollectionId: 0,
			Name: fmt.Sprintf("tag-%04d", i), Color: uint(i),
		})
	}
	if err := DB.CreateInBatches(tags, 500).Error; err != nil {
		t.Fatal(err)
	}
	// 原样回传前 1,000 个（tag-0000..tag-0999）。
	payloadTags := map[string]uint{}
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		payloadTags[fmt.Sprintf("tag-%04d", i)] = uint(i)
	}
	if err := (&TagService{}).UpdateTags(user.Id, payloadTags); err != nil {
		t.Fatal(err)
	}
	names := fetchTagNames(t, user.Id)
	if len(names) != total {
		t.Fatalf("tags after sync = %d, want %d (truncated read must not delete the unseen tag)", len(names), total)
	}
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	if !set["tag-1000"] {
		t.Fatal("tag-1000 (never shown to the client) must be preserved")
	}
	// 同名重建场景（P1-2）：标签 twin 曾被删除、后又以同名重建（新记录）。
	// 旧请求的载荷不含 twin，但仅 upsert 的写回不会按名称删除它——重建记录安全。
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "twin", Color: 77}).Error; err != nil {
		t.Fatal(err)
	}
	// 旧请求载荷：不含 twin（模拟客户端按旧快照回传）。
	stalePayload := map[string]uint{"tag-0000": 0}
	if err := (&TagService{}).UpdateTags(user.Id, stalePayload); err != nil {
		t.Fatal(err)
	}
	var twin model.Tag
	if err := DB.Where("user_id = ? AND name = ?", user.Id, "twin").First(&twin).Error; err != nil {
		t.Fatalf("recreated tag 'twin' was deleted by a stale write-back: %v", err)
	}
	if twin.Color != 77 {
		t.Fatalf("recreated tag 'twin' color = %d, want 77 (identity preserved)", twin.Color)
	}
}
