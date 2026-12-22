package service

import (
	"cmp"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
	"slices"
	"strings"
)

type AddressBookService struct {
}

func (s *AddressBookService) Info(id string) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("id = ?", id).First(p)
	return p
}

func (s *AddressBookService) InfoByUserIdAndId(userid uint, id string) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("user_id = ? and id = ?", userid, id).First(p)
	return p
}

func (s *AddressBookService) InfoByUserIdAndIdAndCid(userid uint, id string, cid uint) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("user_id = ? and id = ? and collection_id = ?", userid, id, cid).First(p)
	return p
}
func (s *AddressBookService) InfoByRowId(id uint) *model.AddressBook {
	p := &model.AddressBook{}
	DB.Where("row_id = ?", id).First(p)
	return p
}
func (s *AddressBookService) ListByUserId(userId, page, pageSize uint) (res *model.AddressBookList) {
	res = s.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
	return
}
func (s *AddressBookService) ListByUserIds(userIds []uint, page, pageSize uint) (res *model.AddressBookList) {
	res = s.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id in (?)", userIds)
	})
	return
}

// AddAddressBook
func (s *AddressBookService) AddAddressBook(ab *model.AddressBook) error {
	return DB.Create(ab).Error
}

// UpdateAddressBook
// UpdateAddressBook synchronizes the legacy (default) address book.
// Issue #30 finding 12: the legacy endpoint is bound to collection 0 —
// custom collections must not be read, written, moved, or deleted through
// this path, and every statement runs in one transaction with error
// propagation.
// LegacyAddressBookSyncLimit is the row cap the legacy /ab GET applies to its
// payload (Issue #30 re-review P1-4). The legacy write-back must not delete
// "rows outside the payload" when the payload is at this cap, because it may be
// truncated — the client never saw the omitted rows.
const LegacyAddressBookSyncLimit = 1000

// ErrLegacySyncSnapshotMissing marks a legacy write-back whose payload matches
// no recorded read for the user (Issue #30 re-review fef88f63 P1, extended in
// 576786b1 P1-1). The deletion scope cannot be confirmed; the endpoint surfaces
// this error as a re-sync prompt instead of inferring deletions.
var ErrLegacySyncSnapshotMissing = errors.New("legacy sync snapshot missing; re-fetch the address book before syncing")

// ErrLegacySyncScopeConflict marks a legacy write-back whose matching recorded
// reads disagree on the deletion scope (Issue #30 re-review 576786b1 P1-1).
// This happens when another client's read interleaved between the editing
// client's read and its write-back: the scope cannot be confirmed, so the
// write-back is refused with a re-sync prompt instead of risking deletion of
// rows the editing client never saw.
var ErrLegacySyncScopeConflict = errors.New("legacy sync reads conflict; re-fetch the address book before syncing")

// LegacySyncReadHistoryLimit bounds how many recent legacy reads are kept per
// user for write-back conflict detection (Issue #30 re-review 576786b1 P1).
const LegacySyncReadHistoryLimit = 5

// RecordLegacySyncSnapshot records one legacy address-book read — the device
// row ids and tag names the GET returned — as the newest entry of the user's
// read history (Issue #30 re-review 576786b1 P1). The history is bounded to
// LegacySyncReadHistoryLimit entries. Write-backs confirm their deletion scope
// against these reads.
func (s *AddressBookService) RecordLegacySyncSnapshot(userId uint, rowIds []uint, tagNames []string) error {
	var snapshot model.AddressBookSyncSnapshot
	err := DB.Where("user_id = ?", userId).First(&snapshot).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		snapshot = model.AddressBookSyncSnapshot{UserId: userId}
	}
	read := model.LegacySyncRead{RowIds: rowIds, TagNames: tagNames}
	snapshot.Reads = append([]model.LegacySyncRead{read}, snapshot.Reads...)
	if len(snapshot.Reads) > LegacySyncReadHistoryLimit {
		snapshot.Reads = snapshot.Reads[:LegacySyncReadHistoryLimit]
	}
	return DB.Save(&snapshot).Error
}

// confirmLegacySyncDeletions computes the deletable ids a legacy write-back may
// act on, given the user's recorded reads (Issue #30 re-review 576786b1 P1).
// `candidateLists` holds, per recorded read, the ids that read returned (device
// row ids or tag names); `kept` holds the ids the payload retains that exist in
// the database; `existing` holds the ids currently in the database.
//
// Per read, the candidate scope is the read's ids minus the ids the payload
// retains, restricted to ids that still exist (ids already gone are no-ops, so
// an older read's already-applied deletions converge with the current one). All
// recorded reads must agree on that scope: agreement means every recent read
// implies the same deletion, so the scope is confirmed. Disagreement means an
// interleaved read (another client's) changed the implied scope, so it is
// refused (ErrLegacySyncScopeConflict) rather than risking deletion of rows the
// editing client never saw. No recorded reads at all means the scope cannot be
// confirmed (ErrLegacySyncSnapshotMissing).
func confirmLegacySyncDeletions[T cmp.Ordered](candidateLists [][]T, kept map[T]struct{}, existing map[T]struct{}) ([]T, error) {
	if len(candidateLists) == 0 {
		return nil, ErrLegacySyncSnapshotMissing
	}
	var confirmed map[T]struct{}
	for i, candidates := range candidateLists {
		scope := make(map[T]struct{})
		for _, c := range candidates {
			if _, k := kept[c]; k {
				continue
			}
			if _, e := existing[c]; e {
				scope[c] = struct{}{}
			}
		}
		if i == 0 {
			confirmed = scope
		} else if !sameIdSet(confirmed, scope) {
			return nil, ErrLegacySyncScopeConflict
		}
	}
	out := make([]T, 0, len(confirmed))
	for c := range confirmed {
		out = append(out, c)
	}
	slices.Sort(out)
	return out, nil
}

func sameIdSet[T comparable](a, b map[T]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func (s *AddressBookService) UpdateAddressBook(abs []*model.AddressBook, userId uint) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return s.updateAddressBookTx(tx, abs, userId)
	})
}

// UpdateAddressBookAndTags applies the legacy address-book and tag write-back
// in a single transaction (Issue #30 re-review P1-4): a tag failure must roll
// back the address-book changes instead of leaving a partial commit.
func (s *AddressBookService) UpdateAddressBookAndTags(abs []*model.AddressBook, userId uint, tags map[string]uint) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := s.updateAddressBookTx(tx, abs, userId); err != nil {
			return err
		}
		return (&TagService{}).updateTagsTx(tx, userId, tags)
	})
}

func (s *AddressBookService) updateAddressBookTx(tx *gorm.DB, abs []*model.AddressBook, userId uint) error {
	//比较peers和数据库中的数据，如果peers中的数据在数据库中不存在，则添加，如果存在则更新，如果数据库中的数据在peers中不存在，则删除
	//1. 获取数据库中的数据（仅限该用户的默认集合）
	var dbABs []*model.AddressBook
	if err := tx.Where("user_id = ? AND collection_id = ?", userId, 0).Find(&dbABs).Error; err != nil {
		return err
	}
	// Issue #30 re-review fef88f63 P1: load the read snapshot up front — without
	// it the deletion scope cannot be confirmed, so the whole write-back is
	// refused (re-sync prompt) instead of inferring deletions from write-back-time
	// row numbers. No upsert runs for an unconfirmable sync.
	var snapshot model.AddressBookSyncSnapshot
	if err := tx.Where("user_id = ?", userId).First(&snapshot).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrLegacySyncSnapshotMissing
		}
		return err
	}
	//2. 比较peers和数据库中的数据
	//2.1 获取peers中的id
	aBIds := make(map[string]*model.AddressBook, len(abs))
	for _, ab := range abs {
		if ab == nil {
			continue
		}
		// The legacy sync owns the default collection only; a client
		// cannot move rows across collections through this endpoint.
		ab.CollectionId = 0
		// Issue #30 finding 21: never take the collection association
		// from client JSON — a nested "collection" object would let GORM
		// upsert arbitrary collection rows during Create.
		ab.Collection = nil
		// RowId is server-assigned; ignore any client-supplied primary
		// key to avoid collisions or row takeover.
		ab.RowId = 0
		aBIds[ab.Id] = ab
	}
	//2.2 获取数据库中的id
	dbABIds := make(map[string]*model.AddressBook, len(dbABs))
	for _, dbAb := range dbABs {
		dbABIds[dbAb.Id] = dbAb
	}
	//2.3 比较peers和数据库中的数据
	for id, ab := range aBIds {
		dbAB, ok := dbABIds[id]
		ab.UserId = userId
		if !ok {
			//添加
			if ab.Platform == "" || ab.Username == "" || ab.Hostname == "" {
				peer := AllService.PeerService.FindById(ab.Id)
				if peer.RowId != 0 {
					ab.Platform = AllService.AddressBookService.PlatformFromOs(peer.Os)
					ab.Username = peer.Username
					ab.Hostname = peer.Hostname
				}
			}
			if err := tx.Create(ab).Error; err != nil {
				return err
			}
		} else {
			//更新（限定到目标用户的默认集合行）
			if err := tx.Model(&model.AddressBook{}).
				Where("row_id = ? AND user_id = ? AND collection_id = ?", dbAB.RowId, userId, 0).
				Updates(ab).Error; err != nil {
				return err
			}
		}
	}
	//2.4 删除（仅限读取历史确认、且不在载荷内的行）
	// Issue #30 re-review 576786b1 P1-1: 删除范围对照用户"读取历史"确认，而非
	// 单一被覆盖的快照。一次读取与载荷匹配，当且仅当载荷保留（且存在）的行都在
	// 该次读取中；确认的删除范围 = 各匹配读取的"读取行 − 保留行"∩ 仍存在的行，
	// 且所有匹配读取必须一致。匹配读取之间存在分歧（另一客户端的读取交错进来、
	// 改变了范围）或没有任何匹配读取时，拒绝写回并提示重新同步——而不是删除编辑
	// 客户端可能从未读到的行。单客户端的正常同步（读取→写回）只有一个匹配读取，
	// 照常执行；重试幂等（历史不变、范围不变）。
	keptRowIds := make(map[uint]struct{}, len(aBIds))
	existingRowIds := make(map[uint]struct{}, len(dbABs))
	for _, dbAb := range dbABs {
		existingRowIds[dbAb.RowId] = struct{}{}
	}
	for id := range aBIds {
		if dbAB, ok := dbABIds[id]; ok {
			keptRowIds[dbAB.RowId] = struct{}{}
		}
	}
	candidateLists := make([][]uint, 0, len(snapshot.Reads))
	for _, r := range snapshot.Reads {
		candidateLists = append(candidateLists, r.RowIds)
	}
	deleteRowIds, err := confirmLegacySyncDeletions(candidateLists, keptRowIds, existingRowIds)
	if err != nil {
		return err
	}
	if len(deleteRowIds) > 0 {
		if err := tx.Where("row_id IN ? AND user_id = ? AND collection_id = ?", deleteRowIds, userId, 0).
			Delete(&model.AddressBook{}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *AddressBookService) List(page, pageSize uint, where func(tx *gorm.DB)) (res *model.AddressBookList) {
	res = &model.AddressBookList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AddressBook{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	// Issue #30 re-review P1-C (b3b7138e round): order the listing
	// deterministically so the legacy GET's truncation (first cap rows by
	// row_id) matches the visible-window deletion in updateAddressBookTx —
	// the write-back must know exactly which rows the client could have seen.
	tx.Order("row_id ASC")
	tx.Find(&res.AddressBooks)
	return
}

func (s *AddressBookService) FromPeer(peer *model.Peer) (a *model.AddressBook) {
	a = &model.AddressBook{}
	a.Id = peer.Id
	a.Username = peer.Username
	a.Hostname = peer.Hostname
	a.UserId = peer.UserId
	a.Platform = s.PlatformFromOs(peer.Os)
	return a
}

// Create 创建
func (s *AddressBookService) Create(u *model.AddressBook) error {
	res := DB.Create(u).Error
	return res
}
func (s *AddressBookService) Delete(u *model.AddressBook) error {
	return DB.Delete(u).Error
}

// Update 更新
func (s *AddressBookService) Update(u *model.AddressBook) error {
	return DB.Model(u).Updates(u).Error
}

// UpdateByMap 更新
func (s *AddressBookService) UpdateByMap(u *model.AddressBook, data map[string]interface{}) error {
	return DB.Model(u).Updates(data).Error
}

// UpdateAll 更新
func (s *AddressBookService) UpdateAll(u *model.AddressBook) error {
	return DB.Model(u).Select("*").Omit("created_at").Updates(u).Error
}

// ShareByWebClient 分享
func (s *AddressBookService) ShareByWebClient(m *model.ShareRecord) error {
	m.ShareToken = uuid.New().String()
	return DB.Create(m).Error
}

// SharedPeer
func (s *AddressBookService) SharedPeer(shareToken string) *model.ShareRecord {
	m := &model.ShareRecord{}
	DB.Where("share_token = ?", shareToken).First(m)
	return m
}

// PlatformFromOs
func (s *AddressBookService) PlatformFromOs(os string) string {
	if strings.Contains(os, "Android") || strings.Contains(os, "android") {
		return "Android"
	}
	if strings.Contains(os, "Windows") || strings.Contains(os, "windows") {
		return "Windows"
	}
	if strings.Contains(os, "Linux") || strings.Contains(os, "linux") {
		return "Linux"
	}
	if strings.Contains(os, "mac") || strings.Contains(os, "Mac") {
		return "Mac OS"
	}
	return ""
}
func (s *AddressBookService) ListByUserIdAndCollectionId(userId, cid, page, pageSize uint) (res *model.AddressBookList) {
	res = s.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", userId, cid)
	})
	return
}
func (s *AddressBookService) ListCollection(page, pageSize uint, where func(tx *gorm.DB)) (res *model.AddressBookCollectionList) {
	res = &model.AddressBookCollectionList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AddressBookCollection{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.AddressBookCollection)
	return
}
func (s *AddressBookService) ListCollectionByIds(ids []uint) (res []*model.AddressBookCollection) {
	DB.Where("id in ?", ids).Find(&res)
	return res
}

func (s *AddressBookService) ListCollectionByUserId(userId uint) (res *model.AddressBookCollectionList) {
	res = s.ListCollection(1, 100, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
	return
}
func (s *AddressBookService) CollectionInfoById(id uint) *model.AddressBookCollection {
	p := &model.AddressBookCollection{}
	DB.Where("id = ?", id).First(p)
	return p
}

func (s *AddressBookService) CollectionReadRules(user *model.User) (res []*model.AddressBookCollectionRule) {
	// personalRules
	var personalRules []*model.AddressBookCollectionRule
	tx2 := DB.Model(&model.AddressBookCollectionRule{})
	tx2.Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypePersonal, user.Id).Find(&personalRules)
	res = append(res, personalRules...)

	//group
	var groupRules []*model.AddressBookCollectionRule
	tx3 := DB.Model(&model.AddressBookCollectionRule{})
	tx3.Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypeGroup, user.GroupId).Find(&groupRules)
	res = append(res, groupRules...)
	return
}

func (s *AddressBookService) UserMaxRule(user *model.User, uid, cid uint) int {
	// ismy?
	if user.Id == uid {
		return model.ShareAddressBookRuleRuleFullControl
	}
	max := 0
	personalRules := &model.AddressBookCollectionRule{}
	tx := DB.Model(personalRules)
	tx.Where("type = ? and collection_id = ? and to_id = ?", model.ShareAddressBookRuleTypePersonal, cid, user.Id).First(&personalRules)
	if personalRules.Id != 0 {
		max = personalRules.Rule
		if max == model.ShareAddressBookRuleRuleFullControl {
			return max
		}
	}

	groupRules := &model.AddressBookCollectionRule{}
	tx2 := DB.Model(groupRules)
	tx2.Where("type = ? and collection_id = ? and to_id = ?", model.ShareAddressBookRuleTypeGroup, cid, user.GroupId).First(&groupRules)
	if groupRules.Id != 0 {
		if groupRules.Rule > max {
			max = groupRules.Rule
		}
		if max == model.ShareAddressBookRuleRuleFullControl {
			return max
		}
	}
	return max
}

func (s *AddressBookService) CheckUserReadPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleRead
}
func (s *AddressBookService) CheckUserWritePrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleReadWrite
}
func (s *AddressBookService) CheckUserFullControlPrivilege(user *model.User, uid, cid uint) bool {
	return s.UserMaxRule(user, uid, cid) >= model.ShareAddressBookRuleRuleFullControl
}

func (s *AddressBookService) CreateCollection(t *model.AddressBookCollection) error {
	return DB.Create(t).Error
}

func (s *AddressBookService) UpdateCollection(t *model.AddressBookCollection) error {
	return DB.Model(t).Updates(t).Error
}

func (s *AddressBookService) DeleteCollection(t *model.AddressBookCollection) error {
	//删除集合下的所有规则、地址簿，再删除集合
	// Issue #30 finding 14: all three deletes run in one transaction with
	// error propagation, so a partially removed collection is never committed.
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("collection_id = ?", t.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
			return err
		}
		if err := tx.Where("collection_id = ?", t.Id).Delete(&model.AddressBook{}).Error; err != nil {
			return err
		}
		return tx.Delete(t).Error
	})
}

func (s *AddressBookService) RuleInfoById(u uint) *model.AddressBookCollectionRule {
	p := &model.AddressBookCollectionRule{}
	DB.Where("id = ?", u).First(p)
	return p
}
func (s *AddressBookService) RulePersonalInfoByToIdAndCid(toid, cid uint) *model.AddressBookCollectionRule {
	return s.RuleInfoByToIdAndCid(model.ShareAddressBookRuleTypePersonal, toid, cid)
}
func (s *AddressBookService) RuleInfoByToIdAndCid(t int, toid, cid uint) *model.AddressBookCollectionRule {
	p := &model.AddressBookCollectionRule{}
	DB.Where("type = ? and to_id = ? and collection_id = ?", t, toid, cid).First(p)
	return p
}
func (s *AddressBookService) CreateRule(t *model.AddressBookCollectionRule) error {
	return DB.Create(t).Error
}

func (s *AddressBookService) ListRules(page uint, size uint, f func(tx *gorm.DB)) *model.AddressBookCollectionRuleList {
	res := &model.AddressBookCollectionRuleList{}
	res.Page = int64(page)
	res.PageSize = int64(size)
	tx := DB.Model(&model.AddressBookCollectionRule{})
	if f != nil {
		f(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, size))
	tx.Find(&res.AddressBookCollectionRule)
	return res
}

func (s *AddressBookService) UpdateRule(t *model.AddressBookCollectionRule) error {
	return DB.Model(t).Updates(t).Error
}

func (s *AddressBookService) DeleteRule(t *model.AddressBookCollectionRule) error {
	return DB.Delete(t).Error
}

// CheckCollectionOwner 检查Collection的所有者
func (s *AddressBookService) CheckCollectionOwner(uid uint, cid uint) bool {
	p := s.CollectionInfoById(cid)
	return p.UserId == uid
}

// BatchUpdateTagsForUser updates the tags of the given address books in one
// statement, scoped to the target user (Issue #30 finding 22): the update is
// atomic and can never touch rows belonging to another user even if the
// caller passes foreign row ids.
func (s *AddressBookService) BatchUpdateTagsForUser(userId uint, abs []*model.AddressBook, tags []string) error {
	ids := make([]uint, 0, len(abs))
	for _, ab := range abs {
		if ab == nil {
			continue
		}
		ids = append(ids, ab.RowId)
	}
	if len(ids) == 0 {
		return nil
	}
	tagsv, _ := json.Marshal(tags)
	return DB.Model(&model.AddressBook{}).
		Where("row_id in ? AND user_id = ?", ids, userId).
		Update("tags", tagsv).Error
}

// CreateAddressBooksInTx creates the given address books in one transaction
// (Issue #30 finding 22): entries that already exist for the same
// user/id/collection are skipped (idempotent), any database error fails the
// whole batch, and no partial state is ever committed. Callers must propagate
// the error — the batch contract is all-or-nothing.
func (s *AddressBookService) CreateAddressBooksInTx(abs []*model.AddressBook) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		for _, ab := range abs {
			if ab == nil || ab.UserId == 0 {
				continue
			}
			var count int64
			if err := tx.Model(&model.AddressBook{}).
				Where("user_id = ? AND id = ? AND collection_id = ?", ab.UserId, ab.Id, ab.CollectionId).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				// Already present: skip idempotently.
				continue
			}
			if err := tx.Create(ab).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
