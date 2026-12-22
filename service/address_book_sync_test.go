package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

func setupABSycTestEnv(t *testing.T, dsn string) {
	t.Helper()
	setupLoginTestEnv(t, dsn)
	if err := DB.AutoMigrate(&model.AddressBook{}, &model.AddressBookSyncSnapshot{}, &model.Tag{}); err != nil {
		t.Fatal(err)
	}
}

// recordClientReadSnapshot 模拟旧版 GET：按 row_id 序读取用户默认集合的前
// cap 条设备、按 name 序读取前 1000 个标签，并记录为最新一次读取——与 Ab
// 处理器为真实客户端所做的一致（Issue #30 复审 576786b1 P1：读取历史含设备
// 与标签）。
func recordClientReadSnapshot(t *testing.T, userId uint) {
	t.Helper()
	var readRows []model.AddressBook
	if err := DB.Where("user_id = ? AND collection_id = 0", userId).
		Order("row_id ASC").Limit(LegacyAddressBookSyncLimit).Find(&readRows).Error; err != nil {
		t.Fatal(err)
	}
	rowIds := make([]uint, 0, len(readRows))
	for _, r := range readRows {
		rowIds = append(rowIds, r.RowId)
	}
	var readTags []model.Tag
	if err := DB.Where("user_id = ? AND collection_id = 0", userId).
		Order("name ASC").Limit(1000).Find(&readTags).Error; err != nil {
		t.Fatal(err)
	}
	tagNames := make([]string, 0, len(readTags))
	for _, tg := range readTags {
		tagNames = append(tagNames, tg.Name)
	}
	if err := (&AddressBookService{}).RecordLegacySyncSnapshot(userId, rowIds, tagNames); err != nil {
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

// TestLegacyAddressBookSyncIsolatedToDefaultCollection 回归 Issue #30 12：
// 旧版 /ab 同步只允许作用于默认集合（cid=0）；自定义集合的设备与标签
// 不得被读取、修改、移动或删除；客户端载荷中的 collection_id 与 row_id
// 不得越权生效。
func TestLegacyAddressBookSyncIsolatedToDefaultCollection(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_isolation?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	// 默认集合：peer-a、peer-b
	if err := DB.Create(&model.AddressBook{Id: "peer-a", UserId: user.Id, CollectionId: 0, Username: "old-a", Hostname: "host-a", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-b", UserId: user.Id, CollectionId: 0, Username: "old-b", Hostname: "host-b", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	// peer-b0：比 peer-b 更新的默认集合行。载荷保留它，使 peer-b 的删除可以
	// 对照客户端快照确认（row_id 不超过载荷中既有行的最大值）——见下方断言。
	if err := DB.Create(&model.AddressBook{Id: "peer-b0", UserId: user.Id, CollectionId: 0, Username: "old-b0", Hostname: "host-b0", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	// 自定义集合：peer-c（不得受旧版同步影响）
	if err := DB.Create(&model.AddressBook{Id: "peer-c", UserId: user.Id, CollectionId: 7, Username: "custom-c", Hostname: "host-c", Platform: "Linux"}).Error; err != nil {
		t.Fatal(err)
	}
	// 标签：默认集合 tag1/tag2，自定义集合 tagX
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag1", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "tag2", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 7, Name: "tagX", Color: 9}).Error; err != nil {
		t.Fatal(err)
	}

	// 载荷：仅默认集合的 peer-a（更新）+ peer-new（新增，携带越权的
	// collection_id=99 与 row_id=777），外加更新的 peer-b0。
	payload := []*model.AddressBook{
		{Id: "peer-a", Username: "new-a", Hostname: "host-a", Platform: "Windows", CollectionId: 99},
		{Id: "peer-b0", Username: "new-b0", Hostname: "host-b0", Platform: "Windows", CollectionId: 99},
		{Id: "peer-new", Username: "new-n", Hostname: "host-n", Platform: "Windows", CollectionId: 99, RowId: 777},
	}
	recordClientReadSnapshot(t, user.Id)
	if err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	if err := (&TagService{}).UpdateTags(user.Id, map[string]uint{"tag1": 5, "tag-new": 6}); err != nil {
		t.Fatal(err)
	}

	// 地址簿：peer-a/peer-b0 更新且被强制回默认集合；peer-b 被删除——载荷
	// 保留了更新的 peer-b0，peer-b 的删除可对照客户端快照确认。若尾行之后
	// 载荷无任何更新行，则该尾行无法确认、必须保留（见重试安全测试）。
	// peer-c 原封不动；peer-new 落在默认集合且 row_id 由服务端分配。
	var books []model.AddressBook
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&books).Error; err != nil {
		t.Fatal(err)
	}
	byID := map[string]model.AddressBook{}
	for _, b := range books {
		byID[b.Id] = b
	}
	if len(books) != 4 {
		t.Fatalf("expected 4 address book rows (peer-a, peer-b0, peer-new, peer-c), got %d: %+v", len(books), books)
	}
	if b := byID["peer-a"]; b.Username != "new-a" || b.CollectionId != 0 {
		t.Fatalf("peer-a not correctly synced into the default collection: %+v", b)
	}
	if b := byID["peer-b0"]; b.Username != "new-b0" || b.CollectionId != 0 {
		t.Fatalf("peer-b0 not correctly synced into the default collection: %+v", b)
	}
	if _, ok := byID["peer-b"]; ok {
		t.Fatal("peer-b should have been deleted from the default collection")
	}
	if b := byID["peer-c"]; b.Username != "custom-c" || b.CollectionId != 7 {
		t.Fatalf("custom collection row was modified by the legacy sync: %+v", b)
	}
	if b := byID["peer-new"]; b.CollectionId != 0 || b.RowId == 777 {
		t.Fatalf("peer-new not isolated to the default collection or kept the client row_id: %+v", b)
	}

	// 标签：默认集合只剩 tag1(color=5) 与 tag-new；tag2 被删除；
	// 自定义集合的 tagX 原封不动。
	var tags []model.Tag
	if err := DB.Where("user_id = ?", user.Id).Order("id").Find(&tags).Error; err != nil {
		t.Fatal(err)
	}
	if len(tags) != 3 {
		t.Fatalf("expected 3 tag rows, got %d: %+v", len(tags), tags)
	}
	for _, tag := range tags {
		switch tag.Name {
		case "tag1":
			if tag.Color != 5 || tag.CollectionId != 0 {
				t.Fatalf("tag1 not synced correctly: %+v", tag)
			}
		case "tag-new":
			if tag.Color != 6 || tag.CollectionId != 0 {
				t.Fatalf("tag-new not created in the default collection: %+v", tag)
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

// TestLegacyAddressBookSyncDoesNotTouchOtherUsers 验证集合同步按用户隔离：
// 其他用户的默认集合行不受影响。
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
	// alice 先 GET（空地址簿 → 空快照），再回传空载荷。
	recordClientReadSnapshot(t, alice.Id)
	if err := (&AddressBookService{}).UpdateAddressBook(nil, alice.Id); err != nil {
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
// UpAb 的地址簿与标签共用同一事务——标签写入失败时地址簿变更整体回滚，
// 不再出现"设备已落库、标签失败"的部分提交。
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
	// 客户端先 GET（读到 peer-existing），再回传载荷。
	recordClientReadSnapshot(t, user.Id)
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

// TestLegacyAddressBookSyncNoMisdeletionAboveLimit 回归 Issue #30 复审 P1-4：
// 旧版 GET 上限 LegacyAddressBookSyncLimit 条；当用户设备数超过上限时回写
// 载荷触顶（可能被截断），"删除载荷外行"步骤必须跳过——否则客户端从未见过的
// 设备会被误删。补充 1001 条往返同步验证。
func TestLegacyAddressBookSyncNoMisdeletionAboveLimit(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_misdeletion?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	total := LegacyAddressBookSyncLimit + 1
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
	// 载荷为前 LegacyAddressBookSyncLimit 条（模拟 GET 上限截断）。
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	recordClientReadSnapshot(t, user.Id)
	if err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	// 全部行必须保留（载荷触顶 → 可能截断 → 跳过删除）。
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != int64(total) {
		t.Fatalf("rows after sync = %d, want %d (no misdeletion for a cap-sized payload)", count, total)
	}
}

// TestLegacyAddressBookSyncTruncatedSnapshotKeepsUnseenRow 回归 Issue #30 复审
// P1-C（b3b7138e 轮）：服务端行数超过 GET 上限时，客户端只能看到前 cap 条
// （row_id 序）。客户端删除其中一条可见行后回传 cap-1 条——原始差集会删除
// 2 条（含一条客户端从未见过的行）。修复后仅可见窗口（前 cap 条）内的行可被
// 删除，窗口外的行（客户端从未见到）始终保留。
func TestLegacyAddressBookSyncTruncatedSnapshotKeepsUnseenRow(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_truncated?mode=memory&cache=shared")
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
	// 客户端看到前 LegacyAddressBookSyncLimit 条（peer-0..peer-999，row_id 序），
	// 删除 peer-500 后回传其余 999 条。
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit-1)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		if i == 500 {
			continue // 客户端删除的行
		}
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	if len(payload) != LegacyAddressBookSyncLimit-1 {
		t.Fatalf("payload size = %d, want %d", len(payload), LegacyAddressBookSyncLimit-1)
	}
	recordClientReadSnapshot(t, user.Id)
	if err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	// 最终 1000 条：peer-500（客户端删除）被移除，peer-1000（可见窗口外、
	// 客户端从未见到）保留。
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != int64(total)-1 {
		t.Fatalf("rows after sync = %d, want %d (only the client-deleted row removed)", count, int64(total)-1)
	}
	var deleted int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ? AND id = ?", user.Id, "peer-500").Count(&deleted).Error; err != nil {
		t.Fatal(err)
	}
	if deleted != 0 {
		t.Fatal("peer-500 (deleted by the client) should be removed")
	}
	var unseen int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ? AND id = ?", user.Id, fmt.Sprintf("peer-%d", total-1)).Count(&unseen).Error; err != nil {
		t.Fatal(err)
	}
	if unseen != 1 {
		t.Fatal("peer-1000 (beyond the visible window) must be preserved")
	}
}

// TestLegacyAddressBookSyncDuplicateSubmissionRetrySafe 回归 Issue #30 复审
// 1e6504d0 P1-2：同一载荷连续提交两次（响应丢失后重试）不得误删客户端从未
// 见过的设备。1001 条：客户端读取前 1000 条、删除其中一条后回传 999。首次
// 提交后剩余 1000 条；原样重试时第 1001 条必须仍保留——旧逻辑在每次写回时
// 重新选取"当前前 1000 行"，首次提交后第 1001 条已进入窗口，重试会将其误删，
// 最终仅剩 999 条。
func TestLegacyAddressBookSyncDuplicateSubmissionRetrySafe(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_retry?mode=memory&cache=shared")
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
	// 客户端读取前 LegacyAddressBookSyncLimit 条（peer-0..peer-999），
	// 删除 peer-500 后回传 999 条。
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit-1)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		if i == 500 {
			continue
		}
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	svc := &AddressBookService{}
	// 客户端先 GET（读到前 1000 条），再连续两次回传同一载荷。
	recordClientReadSnapshot(t, user.Id)
	// 首次提交。
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	// 响应丢失，客户端原样重试同一载荷。
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != int64(total)-1 {
		t.Fatalf("rows after duplicate submission = %d, want %d", count, int64(total)-1)
	}
	// peer-500（客户端显式删除）被移除；peer-1000（客户端从未见过）始终保留。
	var peer500, peer1000 int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ? AND id = ?", user.Id, "peer-500").Count(&peer500).Error; err != nil {
		t.Fatal(err)
	}
	if peer500 != 0 {
		t.Fatal("peer-500 (deleted by the client) should be removed")
	}
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ? AND id = ?", user.Id, "peer-1000").Count(&peer1000).Error; err != nil {
		t.Fatal(err)
	}
	if peer1000 != 1 {
		t.Fatal("peer-1000 (never shown to the client) must survive duplicate submissions")
	}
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

// TestLegacyAddressBookSyncMixedAddDeleteRetryIsIdempotent 回归 Issue #30 复审
// fef88f63 P1：混合增删 + 原样重试。首次写回新增的设备在重试时变成"已有行"，
// 按"写回时既有行的最大 row_id"推断删除范围的旧逻辑会扩大范围、误删客户端
// 从未读到的行。快照语义：删除范围 = 快照 − 载荷，重试时快照不变、范围不变，
// 快照外的行始终保留。
func TestLegacyAddressBookSyncMixedAddDeleteRetryIsIdempotent(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_mixed_retry?mode=memory&cache=shared")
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
	// 客户端读取前 1000 条（快照），删除 peer-500，同时新增一台设备。
	recordClientReadSnapshot(t, user.Id)
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		if i == 500 {
			continue // 客户端删除的行
		}
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	payload = append(payload, &model.AddressBook{
		Id: "peer-new-mixed", Username: "new-mixed", Hostname: "host-new-mixed", Platform: "Windows",
	})
	svc := &AddressBookService{}
	// 首次写回：删除 peer-500、新增 peer-new-mixed。
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	idsAfterFirst := fetchIDSet(t, user.Id)
	// 原样重试：快照不变 → 删除范围不变（peer-500 已不存在，为空操作）；
	// peer-new-mixed 此时已是"已有行"，但不会扩大快照。
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	idsAfterRetry := fetchIDSet(t, user.Id)
	if len(idsAfterFirst) != total {
		t.Fatalf("ids after first write-back = %d, want %d", len(idsAfterFirst), total)
	}
	if !equalStringSlices(idsAfterFirst, idsAfterRetry) {
		t.Fatalf("device ID set changed after retry:\n first = %v\n retry = %v", idsAfterFirst, idsAfterRetry)
	}
	set := map[string]bool{}
	for _, id := range idsAfterRetry {
		set[id] = true
	}
	if set["peer-500"] {
		t.Fatal("peer-500 (deleted by the client) should be removed")
	}
	if !set["peer-1000"] {
		t.Fatal("peer-1000 (outside the snapshot) must survive mixed add/delete retries")
	}
	if !set["peer-new-mixed"] {
		t.Fatal("peer-new-mixed (added by the client) should exist")
	}
}

// TestLegacyAddressBookSyncDeletingLastRowIsApplied 回归 Issue #30 复审
// fef88f63 P1：完整读取 3 条后仅回传前 2 条——第 3 条（最新行）必须被删除。
// 快照确认客户端读到过该行；旧"既有行最大 row_id"逻辑会把它保留。
func TestLegacyAddressBookSyncDeletingLastRowIsApplied(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_last_row?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if err := DB.Create(&model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), UserId: user.Id, CollectionId: 0,
			Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	recordClientReadSnapshot(t, user.Id)
	payload := []*model.AddressBook{
		{Id: "peer-1", Username: "user-1", Hostname: "host-1", Platform: "Windows"},
		{Id: "peer-2", Username: "user-2", Hostname: "host-2", Platform: "Windows"},
	}
	if err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	ids := fetchIDSet(t, user.Id)
	if !equalStringSlices(ids, []string{"peer-1", "peer-2"}) {
		t.Fatalf("deleting the last row was not applied: %v", ids)
	}
}

// TestLegacyAddressBookSyncClearingSingleRowIsApplied 回归 Issue #30 复审
// fef88f63 P1：仅有 1 条时回传空集合——该条必须被删除（快照确认客户端读到过）。
func TestLegacyAddressBookSyncClearingSingleRowIsApplied(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_clear_single?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{
		Id: "peer-only", UserId: user.Id, CollectionId: 0,
		Username: "user-only", Hostname: "host-only", Platform: "Windows",
	}).Error; err != nil {
		t.Fatal(err)
	}
	recordClientReadSnapshot(t, user.Id)
	if err := (&AddressBookService{}).UpdateAddressBook([]*model.AddressBook{}, user.Id); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := DB.Model(&model.AddressBook{}).Where("user_id = ?", user.Id).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("clearing the single-row address book was not applied, count = %d", count)
	}
}

// TestLegacyAddressBookSyncWithoutSnapshotRefuses 回归 Issue #30 复审 fef88f63 P1：
// 未记录快照（客户端未先 GET）时无法确认删除范围——拒绝写回并返回重新同步
// 提示，不按写回时行号推断删除；整体拒绝不产生任何行变更。
func TestLegacyAddressBookSyncWithoutSnapshotRefuses(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_no_snapshot?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		if err := DB.Create(&model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), UserId: user.Id, CollectionId: 0,
			Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	payload := []*model.AddressBook{
		{Id: "peer-1", Username: "user-1", Hostname: "host-1", Platform: "Windows"},
	}
	err := (&AddressBookService{}).UpdateAddressBook(payload, user.Id)
	if !errors.Is(err, ErrLegacySyncSnapshotMissing) {
		t.Fatalf("err = %v, want ErrLegacySyncSnapshotMissing (re-sync prompt)", err)
	}
	// 写回被整体拒绝：不增、不改、不删任何行。
	ids := fetchIDSet(t, user.Id)
	if !equalStringSlices(ids, []string{"peer-1", "peer-2"}) {
		t.Fatalf("refused write-back must not change rows: %v", ids)
	}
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

// TestLegacyAddressBookSyncCrossClientInterleavedReadRefuses 回归 Issue #30 复审
// 576786b1 P1-1：同账号另一客户端在编辑客户端的读取与写回之间再 GET 一次（覆盖
// 读取历史），旧请求的原样重试不得误删编辑客户端从未读到的行。冲突检测后整笔
// 写回被拒绝，设备 ID 集合保持不变。
func TestLegacyAddressBookSyncCrossClientInterleavedReadRefuses(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_cross_client?mode=memory&cache=shared")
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
	// 客户端 A 读取前 1000 条，删除 peer-500，同时新增 peer-new-A。
	recordClientReadSnapshot(t, user.Id)
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		if i == 500 {
			continue
		}
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	payload = append(payload, &model.AddressBook{
		Id: "peer-new-A", Username: "new-A", Hostname: "host-new-A", Platform: "Windows",
	})
	svc := &AddressBookService{}
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	idsAfterFirst := fetchIDSet(t, user.Id)
	// 客户端 B（同账号）再 GET 一次：此时 peer-1000（rid 1001）已进入前 1000，
	// B 的读取覆盖了 A 的读取历史。
	recordClientReadSnapshot(t, user.Id)
	// A 原样重试旧请求：读取历史冲突（B 的读取暗示删除 peer-1000，A 的读取不
	// 暗示）→ 整笔写回被拒绝。
	err := svc.UpdateAddressBook(payload, user.Id)
	if !errors.Is(err, ErrLegacySyncScopeConflict) {
		t.Fatalf("err = %v, want ErrLegacySyncScopeConflict (cross-client conflict)", err)
	}
	// 设备 ID 集合与首次写回后一致：peer-1000（A 从未读到）未被误删。
	idsAfterRetry := fetchIDSet(t, user.Id)
	if !equalStringSlices(idsAfterFirst, idsAfterRetry) {
		t.Fatalf("device ID set changed after refused cross-client retry:\n before = %v\n after = %v", idsAfterFirst, idsAfterRetry)
	}
	set := map[string]bool{}
	for _, id := range idsAfterRetry {
		set[id] = true
	}
	if !set["peer-1000"] {
		t.Fatal("peer-1000 (never read by the editing client) must survive the cross-client interleaved retry")
	}
	if !set["peer-new-A"] {
		t.Fatal("peer-new-A (added by the editing client) should exist")
	}
}

// TestLegacyAddressBookSyncRetryAfterRefreshRefuses 回归 Issue #30 复审 576786b1
// P1-1：同一会话刷新（再执行一次 GET）后，原样重试旧请求不得误删刷新后才进入
// 可见窗口、但旧请求从未读到的行。冲突检测拒绝整笔写回。
func TestLegacyAddressBookSyncRetryAfterRefreshRefuses(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_refresh_retry?mode=memory&cache=shared")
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
	// A 读取前 1000 条，删除 peer-500，回传 999 条。
	recordClientReadSnapshot(t, user.Id)
	payload := make([]*model.AddressBook, 0, LegacyAddressBookSyncLimit-1)
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		if i == 500 {
			continue
		}
		payload = append(payload, &model.AddressBook{
			Id: fmt.Sprintf("peer-%d", i), Username: fmt.Sprintf("user-%d", i), Hostname: fmt.Sprintf("host-%d", i), Platform: "Windows",
		})
	}
	svc := &AddressBookService{}
	if err := svc.UpdateAddressBook(payload, user.Id); err != nil {
		t.Fatal(err)
	}
	idsAfterFirst := fetchIDSet(t, user.Id) // 1000 条
	// A 刷新（再执行一次 GET）：peer-1000（rid 1001）此时已进入前 1000。
	recordClientReadSnapshot(t, user.Id)
	// A 原样重试旧请求：读取历史冲突 → 拒绝。
	err := svc.UpdateAddressBook(payload, user.Id)
	if !errors.Is(err, ErrLegacySyncScopeConflict) {
		t.Fatalf("err = %v, want ErrLegacySyncScopeConflict (post-refresh stale retry)", err)
	}
	idsAfterRetry := fetchIDSet(t, user.Id)
	if !equalStringSlices(idsAfterFirst, idsAfterRetry) {
		t.Fatalf("device ID set changed after refused post-refresh retry:\n before = %v\n after = %v", idsAfterFirst, idsAfterRetry)
	}
	set := map[string]bool{}
	for _, id := range idsAfterRetry {
		set[id] = true
	}
	if !set["peer-1000"] {
		t.Fatal("peer-1000 must survive the post-refresh retry of the stale request")
	}
}

// TestLegacyAddressBookSyncTagTruncationRoundTrip 回归 Issue #30 复审 576786b1
// P1-2：标签数量超过 GET 上限时客户端只能读到前 1000 个；原样回传不得删除客户端
// 从未见过的第 1001 个标签。
func TestLegacyAddressBookSyncTagTruncationRoundTrip(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_tag_trunc?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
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
	// 客户端读取前 1000 个（tag-0000..tag-0999）并原样回传。
	recordClientReadSnapshot(t, user.Id)
	payloadTags := map[string]uint{}
	for i := 0; i < LegacyAddressBookSyncLimit; i++ {
		payloadTags[fmt.Sprintf("tag-%04d", i)] = uint(i)
	}
	if err := (&TagService{}).UpdateTags(user.Id, payloadTags); err != nil {
		t.Fatal(err)
	}
	// 全部 1001 个标签保留：tag-1000（从未见过）不被删除。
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
}

// TestLegacyAddressBookSyncTagAddedAfterReadPreserved 回归 Issue #30 复审
// 576786b1 P1-2：客户端读取之后另一客户端新增标签，旧请求的写回不得删除该编辑
// 客户端从未读到的标签。
func TestLegacyAddressBookSyncTagAddedAfterReadPreserved(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_tag_added?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t1", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t2", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	// A 读取（t1、t2）。
	recordClientReadSnapshot(t, user.Id)
	// B 新增 t3。
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t3", Color: 3}).Error; err != nil {
		t.Fatal(err)
	}
	// A 按所读回传 {t1, t2}（更新 t1 颜色）。
	if err := (&TagService{}).UpdateTags(user.Id, map[string]uint{"t1": 10, "t2": 2}); err != nil {
		t.Fatal(err)
	}
	names := fetchTagNames(t, user.Id)
	if !equalStringSlices(names, []string{"t1", "t2", "t3"}) {
		t.Fatalf("tag set after sync = %v, want [t1 t2 t3] (t3 added after the read must survive)", names)
	}
	var t1 model.Tag
	if err := DB.Where("user_id = ? AND name = ?", user.Id, "t1").First(&t1).Error; err != nil {
		t.Fatal(err)
	}
	if t1.Color != 10 {
		t.Fatalf("t1 color = %d, want 10", t1.Color)
	}
}

// TestLegacyAddressBookSyncConflictRollsBackDevicesAndTags 回归 Issue #30 复审
// 576786b1 P1-1/P1-2：读取历史发生冲突时整笔写回被拒绝——设备与标签变更一并
// 回滚（UpAb 联合事务），不出现部分提交。
func TestLegacyAddressBookSyncConflictRollsBackDevicesAndTags(t *testing.T) {
	setupABSycTestEnv(t, "file:ab_sync_conflict_rollback?mode=memory&cache=shared")
	user := model.User{Username: "alice", AuthSource: model.AuthSourceLocal}
	if err := DB.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-a", UserId: user.Id, CollectionId: 0, Username: "orig-a", Hostname: "host-a", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.AddressBook{Id: "peer-b", UserId: user.Id, CollectionId: 0, Username: "orig-b", Hostname: "host-b", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t1", Color: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t2", Color: 2}).Error; err != nil {
		t.Fatal(err)
	}
	// A 读取（peer-a、peer-b；t1、t2）。
	recordClientReadSnapshot(t, user.Id)
	// B（同账号）新增 peer-c + t3，随后执行一次 GET。
	if err := DB.Create(&model.AddressBook{Id: "peer-c", UserId: user.Id, CollectionId: 0, Username: "orig-c", Hostname: "host-c", Platform: "Windows"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&model.Tag{UserId: user.Id, CollectionId: 0, Name: "t3", Color: 3}).Error; err != nil {
		t.Fatal(err)
	}
	recordClientReadSnapshot(t, user.Id)
	// A 按所读回传（peer-a、peer-b；t1、t2），更新 peer-a 用户名与 t1 颜色。
	// 读取历史冲突（B 的读取暗示删除 peer-c，A 的读取不暗示）→ 整笔写回被拒绝。
	payload := []*model.AddressBook{
		{Id: "peer-a", Username: "new-a", Hostname: "host-a", Platform: "Windows"},
		{Id: "peer-b", Username: "orig-b", Hostname: "host-b", Platform: "Windows"},
	}
	err := (&AddressBookService{}).UpdateAddressBookAndTags(payload, user.Id, map[string]uint{"t1": 10, "t2": 2})
	if !errors.Is(err, ErrLegacySyncScopeConflict) {
		t.Fatalf("err = %v, want ErrLegacySyncScopeConflict", err)
	}
	// 整体回滚：peer-a 保持原用户名、peer-c 仍在；t1 颜色不变、t3 仍在。
	var peerA model.AddressBook
	if err := DB.Where("user_id = ? AND id = ?", user.Id, "peer-a").First(&peerA).Error; err != nil {
		t.Fatal(err)
	}
	if peerA.Username != "orig-a" {
		t.Fatalf("peer-a username = %q, want orig-a (rolled back)", peerA.Username)
	}
	var t1 model.Tag
	if err := DB.Where("user_id = ? AND name = ?", user.Id, "t1").First(&t1).Error; err != nil {
		t.Fatal(err)
	}
	if t1.Color != 1 {
		t.Fatalf("t1 color = %d, want 1 (rolled back)", t1.Color)
	}
	ids := fetchIDSet(t, user.Id)
	if !equalStringSlices(ids, []string{"peer-a", "peer-b", "peer-c"}) {
		t.Fatalf("device set = %v, want [peer-a peer-b peer-c]", ids)
	}
	names := fetchTagNames(t, user.Id)
	if !equalStringSlices(names, []string{"t1", "t2", "t3"}) {
		t.Fatalf("tag set = %v, want [t1 t2 t3]", names)
	}
}
