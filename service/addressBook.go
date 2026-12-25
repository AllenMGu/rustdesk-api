package service

import (
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"sort"
	"strings"
)

type AddressBookService struct {
}

// ErrAddressBookNotFound is returned by DeleteByIdsInTx when one of the
// requested address-book entries does not exist, so the controller can map it
// to ItemNotFound. Issue #30 re-review 3d77c1f8 #22.
var ErrAddressBookNotFound = errors.New("address book entry not found")
var ErrAddressBookCollectionNotFound = errors.New("address book collection not found or not owned by the target user")
var ErrPeerNotFound = errors.New("device not found or not owned by the target user")
var ErrUserNotFound = errors.New("target user not found")

// testCollectionLockHook is a TEST-ONLY seam (Issue #30 re-review 31179b34
// P3-1): when non-nil, the address-book creation paths call it immediately
// AFTER acquiring the collection lock (before writing), so a concurrency test
// can pause the import mid-transaction and observe the delete side blocking on
// the same lock. It is nil in production and must never be set outside tests.
var testCollectionLockHook func(tx *gorm.DB)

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
// payload (Issue #30 re-review P1-4). The legacy write-back is upsert-only
// (Issue #30 re-review 81c086ca option A): it never deletes rows that are
// absent from the payload, so a truncated read can never expose rows for
// deletion and no cross-client or stale request can cause a misdeletion.
const LegacyAddressBookSyncLimit = 1000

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
	//比较peers和数据库中的数据：peers 中不存在的添加、存在的更新；peers 中缺席
	//的数据库行一律保留。Issue #30 复审 81c086ca（方案 A）：旧版写回为"仅 upsert"，
	//不再按缺项推断删除——删除属于显式删除操作的职责。
	//1. 获取数据库中的数据（仅限该用户的默认集合）
	var dbABs []*model.AddressBook
	if err := tx.Where("user_id = ? AND collection_id = ?", userId, 0).Find(&dbABs).Error; err != nil {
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
				// Issue #30 re-review 1057598e P2: 在**当前事务**内补全设备信息。
				// 原先经全局 DB 的 PeerService.FindById 在 MaxOpenConns=1 时会等待
				// 事务已持有的唯一连接之外的空闲连接，而外层事务又在等补全结果——
				// 互相等待造成死锁。改用 tx 复用事务连接；并区分"查无此 peer"
				// （保留空字段照常创建）与数据库错误（向上返回）。
				var peer model.Peer
				if err := tx.Where("id = ?", ab.Id).First(&peer).Error; err != nil {
					if !errors.Is(err, gorm.ErrRecordNotFound) {
						return err
					}
				} else {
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
	// Issue #30 re-review 81c086ca (option A): 旧版写回为"仅 upsert"——载荷中
	// 存在的设备被新增/更新，载荷中**缺席**的设备一律保留、不删除。此前按
	// "快照/读取历史 − 载荷"推断删除的做法无法在不绑定读取版本的前提下区分
	// "客户端看到后删除"与"客户端从未读到"（两者结构相同），跨客户端交错、
	// 历史挤出、重试旧请求都会误删；旧协议（AddressBookFormData 仅
	// tags/peers/tag_colors）又无法携带版本。故彻底移除推断删除：删除属于
	// 显式删除操作的职责（本端点不再承担）。这样任何读不到的行都不会被误删，
	// 重试天然幂等（upsert 重复执行结果一致）。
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

// DeleteByIdsInTx deletes the listed address-book entries of one user/collection
// in a single transaction. Every entry must exist and every delete must
// succeed; otherwise the whole batch rolls back, so a mid-batch failure never
// leaves some entries deleted while others survive (Issue #30 re-review
// 3d77c1f8 #22 — the old per-item loop committed each delete as it went).
func (s *AddressBookService) DeleteByIdsInTx(userid uint, cid uint, ids []string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		for _, id := range ids {
			// Issue #30 re-review d2d12332 P2-7: delete with the user/collection/
			// primary-key predicate and require exactly one affected row. A
			// conditional DELETE closes the find-then-delete race (a concurrent
			// delete cannot slip in between), and RowsAffected==0 means the row
			// was not there to delete — roll the whole batch back instead of
			// silently committing the remaining items.
			res := tx.Where("user_id = ? and id = ? and collection_id = ?", userid, id, cid).Delete(&model.AddressBook{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrAddressBookNotFound
			}
		}
		return nil
	})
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
func (s *AddressBookService) ListCollectionByIds(ids []uint) (res []*model.AddressBookCollection, err error) {
	// Issue #30 re-review bc961bc6 P2-7: propagate a read failure instead of an
	// empty collection set that would silently drop shared profiles.
	if err = DB.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

func (s *AddressBookService) ListCollectionByUserId(userId uint) (res *model.AddressBookCollectionList) {
	res = s.ListCollection(1, 100, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
	return
}

// ListAllCollectionsByUserId enumerates every collection owned by a user using
// stable keyset pagination on the collection primary key (id). The old
// ListCollectionByUserId fetched a single page of 100, so owners with more than
// 100 collections had the rest silently omitted from server-config and shared
// profiles (Issue #30 re-review 3d77c1f8 #19). Keyset pagination
// (id > lastId ORDER BY id ASC) is stable against concurrent inserts/deletes
// during iteration and never skips or repeats a row, unlike offset paging.
func (s *AddressBookService) ListAllCollectionsByUserId(userId uint) ([]*model.AddressBookCollection, error) {
	const batchSize = 500
	collections := make([]*model.AddressBookCollection, 0)
	lastId := uint(0)
	for {
		var batch []*model.AddressBookCollection
		if err := DB.Where("user_id = ? AND id > ?", userId, lastId).
			Order("id ASC").
			Limit(batchSize).
			Find(&batch).Error; err != nil {
			// Issue #30 re-review d2d12332 P2-8: propagate the error instead of
			// returning a partial list as if it were complete — a transient read
			// failure must not surface as a successful (but incomplete) response.
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		collections = append(collections, batch...)
		lastId = batch[len(batch)-1].Id
		if len(batch) < batchSize {
			break
		}
	}
	return collections, nil
}
func (s *AddressBookService) CollectionInfoById(id uint) *model.AddressBookCollection {
	p := &model.AddressBookCollection{}
	DB.Where("id = ?", id).First(p)
	return p
}

func (s *AddressBookService) CollectionReadRules(user *model.User) (res []*model.AddressBookCollectionRule, err error) {
	// Issue #30 re-review bc961bc6 P2-7: propagate a read failure instead of an
	// empty rule set that would silently drop the user's shared collections.
	var personalRules []*model.AddressBookCollectionRule
	if err = DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypePersonal, user.Id).
		Find(&personalRules).Error; err != nil {
		return nil, err
	}
	res = append(res, personalRules...)

	var groupRules []*model.AddressBookCollectionRule
	if err = DB.Model(&model.AddressBookCollectionRule{}).
		Where("type = ? and to_id = ? and rule > 0", model.ShareAddressBookRuleTypeGroup, user.GroupId).
		Find(&groupRules).Error; err != nil {
		return nil, err
	}
	res = append(res, groupRules...)
	return res, nil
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
		// Issue #30 re-review 9ce416e7 P2-1: lock the collection row FIRST (fixed
		// order: collection before its children) so a concurrent create path that
		// holds the collection lock serializes against this deletion, instead of
		// cleaning up children and THEN waiting for the parent row (which could let
		// a stale collection_id insert commit an orphan). SQLite serializes writers.
		var lockedColl model.AddressBookCollection
		cq := tx.Model(&model.AddressBookCollection{}).Where("id = ?", t.Id)
		if tx.Dialector.Name() != "sqlite" {
			cq = cq.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := cq.First(&lockedColl).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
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

// BatchUpdateTagsForUser updates the tags of the requested rows in one
// transaction, scoped to the target user (Issue #30 finding 22 + re-review
// bc961bc6 P2-6). It takes the ORIGINAL requested row ids and verifies, inside
// the transaction, that the COMPLETE set exists for the user before updating:
// a Count that succeeds while the row load fails - or a truncated load - can no
// longer report success while writing only part of the batch, and foreign row
// ids are rejected (the count is scoped to the user). Completeness is checked
// by the pre-update count, NOT by RowsAffected, so unchanged tag values are
// fine across databases (their no-change update counts differ).
func (s *AddressBookService) BatchUpdateTagsForUser(userId uint, rowIds []uint, tags []string) error {
	if len(rowIds) == 0 {
		// A genuinely empty request is a no-op (the controller rejects an empty
		// batch with ParamsError before reaching here). A NON-empty request that
		// yields no valid ids falls through to ErrAddressBookNotFound below.
		return nil
	}
	seen := make(map[uint]bool, len(rowIds))
	ids := make([]uint, 0, len(rowIds))
	for _, id := range rowIds {
		if id == 0 {
			// Issue #30 re-review 564f41f3 P2-5: an illegal id (0) rejects the whole
			// batch instead of being silently dropped, so a request like [101, 0] can
			// no longer update only 101 while reporting success.
			return ErrAddressBookNotFound
		}
		if seen[id] {
			continue // duplicate ids are collapsed, not illegal
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return ErrAddressBookNotFound
	}
	tagsv, _ := json.Marshal(tags)
	return DB.Transaction(func(tx *gorm.DB) error {
		// Issue #30 re-review 74288a16 P2-4: lock the target rows in a FIXED order
		// (row_id ASC) before reading or updating them, so a concurrent
		// delete/transfer cannot slip in between the existence check and the update
		// on MySQL/PostgreSQL. SQLite serializes writers, so it skips the row lock
		// and relies on the transaction. The locked set is verified complete; the
		// update does not gate on RowsAffected, preserving the success semantics
		// when the tag values are unchanged.
		var rows []model.AddressBook
		q := tx.Model(&model.AddressBook{}).
			Where("row_id in ? AND user_id = ?", ids, userId).
			Order("row_id ASC")
		if tx.Dialector.Name() != "sqlite" {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != len(ids) {
			return ErrAddressBookNotFound
		}
		return tx.Model(&model.AddressBook{}).
			Where("row_id in ? AND user_id = ?", ids, userId).
			Update("tags", tagsv).Error
	})
}

// PeerImportRequest describes a batch of devices imported into the target
// user's address book. PeerRowIds are the peers' PRIMARY keys exactly as
// selected by the controller. Issue #30 re-review 04dcf086 P2-2: the service
// re-locks THOSE rows inside the write transaction (fixed row_id order), so a
// device deleted / recreated / transferred between the controller's read and
// this write is rejected instead of silently importing a different record that
// happens to share a business id.
type PeerImportRequest struct {
	PeerRowIds   []uint
	UserId       uint // target address-book owner
	CollectionId uint
	Tags         []byte
}

// CreatePeerImportedAddressBooksInTx imports devices selected by their peer
// PRIMARY keys, all-or-nothing (Issue #30 finding 22). requirePeerOwnership:
// a personal import requires every device to belong to the target user; an
// admin import allows any owner. Inside the transaction the selected peer rows
// are locked in fixed (row_id ASC) order, the locked set is verified complete,
// ownership is checked, and the entries are built from the locked rows' CURRENT
// attributes. An invalid selection (deleted row, transferred device, foreign
// collection, missing target user) rejects the WHOLE batch with zero writes;
// entries that already exist are skipped idempotently.
func (s *AddressBookService) CreatePeerImportedAddressBooksInTx(req PeerImportRequest, requirePeerOwnership bool) error {
	ids := make([]uint, 0, len(req.PeerRowIds))
	seen := make(map[uint]bool, len(req.PeerRowIds))
	for _, id := range req.PeerRowIds {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return ErrPeerNotFound
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		// Issue #30 re-review 9ce416e7 P2-1: lock the target user, then the
		// non-default collection, in a FIXED order (user -> collection -> peers)
		// BEFORE reading or writing. A plain Count let a concurrent user/collection
		// deletion commit between the check and the insert, writing an orphan
		// (MySQL/PG migrations disable auto-FK, so the DB will not reject it).
		// SQLite serializes writers, so the locks are skipped there.
		var lockedUser model.User
		uq := tx.Model(&model.User{}).Where("id = ?", req.UserId)
		if tx.Dialector.Name() != "sqlite" {
			uq = uq.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := uq.First(&lockedUser).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		// The collection (when set) must belong to the target user (bc961bc6 P2-5).
		if req.CollectionId != 0 {
			var lockedColl model.AddressBookCollection
			cq := tx.Model(&model.AddressBookCollection{}).
				Where("id = ? AND user_id = ?", req.CollectionId, req.UserId)
			if tx.Dialector.Name() != "sqlite" {
				cq = cq.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			if err := cq.First(&lockedColl).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrAddressBookCollectionNotFound
				}
				return err
			}
			// Issue #30 re-review 31179b34 P3-1: test-only pause point AFTER the
			// collection lock is held (nil in production).
			if testCollectionLockHook != nil {
				testCollectionLockHook(tx)
			}
		}
		// Lock the SELECTED peer rows in a FIXED order and verify the set is
		// complete: a row deleted between the read and this write makes the
		// locked set short, rejecting the batch instead of importing a
		// same-business-id look-alike (04dcf086 P2-2).
		var peers []model.Peer
		q := tx.Model(&model.Peer{}).
			Where("row_id in ?", ids).
			Order("row_id ASC")
		if tx.Dialector.Name() != "sqlite" {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Find(&peers).Error; err != nil {
			return err
		}
		if len(peers) != len(ids) {
			return ErrPeerNotFound
		}
		// Personal import: every device must STILL belong to the target user.
		if requirePeerOwnership {
			for i := range peers {
				if peers[i].UserId != req.UserId {
					return ErrPeerNotFound
				}
			}
		}
		// Build the entries from the LOCKED rows' current attributes; existing
		// entries are skipped idempotently; any error rolls back the batch.
		for i := range peers {
			ab := s.FromPeer(&peers[i])
			ab.UserId = req.UserId // target owner (an admin import may cross users)
			ab.CollectionId = req.CollectionId
			ab.Tags = req.Tags
			var count int64
			if err := tx.Model(&model.AddressBook{}).
				Where("user_id = ? AND id = ? AND collection_id = ?", ab.UserId, ab.Id, ab.CollectionId).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				continue
			}
			if err := tx.Create(ab).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// CreateAddressBooksManualInTx creates manually-entered address-book rows (the
// admin batch-create form), all-or-nothing (Issue #30 finding 22): entries that
// already exist for the same user/id/collection are skipped (idempotent), any
// database error fails the whole batch, and no partial state is ever committed.
// NO device is involved and the entries' own fields are authoritative — the
// peer re-fetch that protects device imports must NOT apply here (Issue #30
// re-review 04dcf086 P2-1: requiring a Peer for manual creation rejected
// unregistered ids with ErrPeerNotFound and overwrote hand-entered
// username/hostname/platform from an unrelated device row). The target-user and
// collection verification, idempotent dedupe, and transaction are kept.
func (s *AddressBookService) CreateAddressBooksManualInTx(abs []*model.AddressBook) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		// Issue #30 re-review 9ce416e7 P2-2: a zero user id is invalid; reject the
		// WHOLE batch instead of silently skipping it (which let a mixed list like
		// [valid, 0] partially succeed). The controller rejects these up front; this
		// is defense in depth for any other caller.
		for _, ab := range abs {
			if ab != nil && ab.UserId == 0 {
				return ErrUserNotFound
			}
		}
		// Issue #30 re-review 9ce416e7 P2-1: lock the distinct target users, then
		// the distinct non-default collections, in a FIXED (id ASC) order before
		// writing, so a concurrent user/collection deletion cannot commit between
		// the check and the insert (MySQL/PG have no auto-FK to reject orphans).
		// SQLite serializes writers (locks skipped).
		userIds := make([]uint, 0, len(abs))
		seenUser := make(map[uint]bool, len(abs))
		collIds := make([]uint, 0, len(abs))
		seenColl := make(map[uint]bool, len(abs))
		for _, ab := range abs {
			if ab == nil || ab.UserId == 0 {
				continue
			}
			if !seenUser[ab.UserId] {
				seenUser[ab.UserId] = true
				userIds = append(userIds, ab.UserId)
			}
			if ab.CollectionId != 0 && !seenColl[ab.CollectionId] {
				seenColl[ab.CollectionId] = true
				collIds = append(collIds, ab.CollectionId)
			}
		}
		sort.Slice(userIds, func(i, j int) bool { return userIds[i] < userIds[j] })
		sort.Slice(collIds, func(i, j int) bool { return collIds[i] < collIds[j] })
		if len(userIds) > 0 {
			var users []model.User
			uq := tx.Model(&model.User{}).Where("id in ?", userIds).Order("id ASC")
			if tx.Dialector.Name() != "sqlite" {
				uq = uq.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			if err := uq.Find(&users).Error; err != nil {
				return err
			}
			if len(users) != len(userIds) {
				return ErrUserNotFound
			}
		}
		// Load + lock the collections; record owners for the per-entry check.
		collOwner := make(map[uint]uint, len(collIds))
		if len(collIds) > 0 {
			var colls []model.AddressBookCollection
			cq := tx.Model(&model.AddressBookCollection{}).Where("id in ?", collIds).Order("id ASC")
			if tx.Dialector.Name() != "sqlite" {
				cq = cq.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			if err := cq.Find(&colls).Error; err != nil {
				return err
			}
			if len(colls) != len(collIds) {
				return ErrAddressBookCollectionNotFound
			}
			for _, c := range colls {
				collOwner[c.Id] = c.UserId
			}
			// Issue #30 re-review 31179b34 P3-1: test-only pause point AFTER the
			// collection locks are held (nil in production).
			if testCollectionLockHook != nil {
				testCollectionLockHook(tx)
			}
		}
		for _, ab := range abs {
			if ab == nil || ab.UserId == 0 {
				continue
			}
			// The entry's collection (when set) must belong to the entry's user.
			if ab.CollectionId != 0 {
				owner, ok := collOwner[ab.CollectionId]
				if !ok || owner != ab.UserId {
					return ErrAddressBookCollectionNotFound
				}
			}
			var count int64
			if err := tx.Model(&model.AddressBook{}).
				Where("user_id = ? AND id = ? AND collection_id = ?", ab.UserId, ab.Id, ab.CollectionId).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				continue
			}
			if err := tx.Create(ab).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
