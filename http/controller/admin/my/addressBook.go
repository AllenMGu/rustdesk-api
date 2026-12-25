package my

import (
	"encoding/json"
	"errors"
	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/request/admin"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"gorm.io/gorm"
)

type AddressBook struct{}

// List 列表
// @Tags 我的地址簿
// @Summary 地址簿列表
// @Description 地址簿列表
// @Accept  json
// @Produce  json
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Param user_id query int false "用户id"
// @Success 200 {object} response.Response{data=model.AddressBookList}
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/list [get]
// @Security token
func (ct *AddressBook) List(c *gin.Context) {
	query := &admin.AddressBookQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	query.UserId = int(u.Id)
	res := service.AllService.AddressBookService.List(query.Page, query.PageSize, func(tx *gorm.DB) {
		//预加载地址簿名称
		tx.Preload("Collection", func(txc *gorm.DB) *gorm.DB {
			return txc.Select("id,name")
		})
		if query.Id != "" {
			tx.Where("id like ?", "%"+query.Id+"%")
		}
		tx.Where("user_id = ?", query.UserId)
		if query.Username != "" {
			tx.Where("username like ?", "%"+query.Username+"%")
		}
		if query.Hostname != "" {
			tx.Where("hostname like ?", "%"+query.Hostname+"%")
		}
		if query.CollectionId != nil && *query.CollectionId >= 0 {
			tx.Where("collection_id = ?", query.CollectionId)
		}
	})

	abCIds := make([]uint, 0)
	for _, ab := range res.AddressBooks {
		abCIds = append(abCIds, ab.CollectionId)
	}
	response.Success(c, res)
}

// Create 创建地址簿
// @Tags 我的地址簿
// @Summary 创建地址簿
// @Description 创建地址簿
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "地址簿信息"
// @Success 200 {object} response.Response{data=model.AddressBook}
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/create [post]
// @Security token
func (ct *AddressBook) Create(c *gin.Context) {
	f := &admin.AddressBookForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	t := f.ToAddressBook()
	u := service.AllService.UserService.CurUser(c)
	t.UserId = u.Id
	if t.CollectionId > 0 && !service.AllService.AddressBookService.CheckCollectionOwner(t.UserId, t.CollectionId) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	ex := service.AllService.AddressBookService.InfoByUserIdAndIdAndCid(t.UserId, t.Id, t.CollectionId)
	if ex.RowId > 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
		return
	}

	err := service.AllService.AddressBookService.Create(t)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Update 编辑
// @Tags 我的地址簿
// @Summary 地址簿编辑
// @Description 地址簿编辑
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "地址簿信息"
// @Success 200 {object} response.Response{data=model.AddressBook}
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/update [post]
// @Security token
func (ct *AddressBook) Update(c *gin.Context) {
	f := &admin.AddressBookForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if f.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if f.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}

	ex := service.AllService.AddressBookService.InfoByRowId(f.RowId)
	if ex.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if ex.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}
	t := f.ToAddressBook()
	if t.CollectionId > 0 && !service.AllService.AddressBookService.CheckCollectionOwner(t.UserId, t.CollectionId) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	err := service.AllService.AddressBookService.UpdateAll(t)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Delete 删除
// @Tags 我的地址簿
// @Summary 地址簿删除
// @Description 地址簿删除
// @Accept  json
// @Produce  json
// @Param body body admin.AddressBookForm true "地址簿信息"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book/delete [post]
// @Security token
func (ct *AddressBook) Delete(c *gin.Context) {
	f := &admin.AddressBookForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.RowId
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	ex := service.AllService.AddressBookService.InfoByRowId(f.RowId)
	if ex.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if ex.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}
	err := service.AllService.AddressBookService.Delete(ex)
	if err == nil {
		response.Success(c, nil)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
	return
}
func (ct *AddressBook) BatchCreateFromPeers(c *gin.Context) {
	f := &admin.BatchCreateFromPeersForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)

	if f.CollectionId != 0 {
		collection := service.AllService.AddressBookService.CollectionInfoById(f.CollectionId)
		if collection.Id == 0 {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if collection.UserId != u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
	}
	if len(f.PeerIds) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	pl := int64(len(f.PeerIds))
	// Issue #30 re-review 3d77c1f8 #22: bound the batch size explicitly — the
	// paginated peer load below saturates at MaxPageSize, and an unbounded list
	// would be truncated, silently importing only part of the batch.
	if pl > service.MaxPageSize {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	// Issue #30 re-review d2d12332 P2-6: load the peers in ONE consistent query
	// and verify the actual ID set before writing. The old PeerService.List ran
	// Count and Find as separate queries without propagating the Find error, so
	// a device moving between the two reads (or a failed Find) could import
	// fewer peers than requested while still reporting success. Requested IDs
	// are de-duplicated; every unique ID must resolve to a peer owned by the user.
	uniquePeerIds := make([]uint, 0, len(f.PeerIds))
	seenPeerIds := make(map[uint]bool, len(f.PeerIds))
	for _, id := range f.PeerIds {
		if !seenPeerIds[id] {
			seenPeerIds[id] = true
			uniquePeerIds = append(uniquePeerIds, id)
		}
	}
	peers, listErr := service.AllService.PeerService.ListByRowIdsForUser(uniquePeerIds, u.Id)
	if listErr != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+listErr.Error())
		return
	}
	if len(peers) != len(uniquePeerIds) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}

	tags, _ := json.Marshal(f.Tags)
	// Issue #30 re-review 04dcf086 P2-2: pass the selected peer PRIMARY keys;
	// the service re-locks those exact rows inside the write transaction (fixed
	// order), verifies personal ownership, and builds the entries from the
	// locked rows' CURRENT attributes — a deleted / recreated / transferred
	// device is rejected instead of importing a same-business-id look-alike.
	req := service.PeerImportRequest{
		PeerRowIds:   uniquePeerIds,
		UserId:       u.Id,
		CollectionId: f.CollectionId,
		Tags:         tags,
	}
	// Issue #30 re-review 3d77c1f8 #22: all-or-nothing transactional creation
	// with error propagation (the old loop discarded Create errors, so a
	// per-item failure could leave a partial import). Existing entries are
	// skipped idempotently inside the transaction.
	if err := service.AllService.AddressBookService.CreatePeerImportedAddressBooksInTx(req, true); err != nil {
		// Issue #30 re-review bc961bc6 P2-5: an in-transaction re-verification
		// failure (device transferred away, or collection no longer owned) rejected
		// the batch - report it as not-found rather than a generic failure.
		if errors.Is(err, service.ErrPeerNotFound) || errors.Is(err, service.ErrAddressBookCollectionNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		}
		return
	}
	response.Success(c, nil)
}

func (ct *AddressBook) BatchUpdateTags(c *gin.Context) {
	f := &admin.BatchUpdateTagsForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)

	// Issue #30 finding 22: bound the batch and require every requested row
	// to exist — a truncated load would silently update only part of the
	// batch while reporting success.
	if len(f.RowIds) == 0 || len(f.RowIds) > service.MaxPageSize {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	// Issue #30 re-review bc961bc6 P2-6: pass the ORIGINAL requested ids to a
	// transactional update that verifies the complete set per user inside the
	// transaction. The previous flow trusted a List whose Find error was ignored:
	// a Count that succeeded while the row load failed would pass the Total check
	// and then update only part of the batch (or nothing) while reporting success.
	err := service.AllService.AddressBookService.BatchUpdateTagsForUser(u.Id, f.RowIds, f.Tags)
	if err != nil {
		if errors.Is(err, service.ErrAddressBookNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		}
		return
	}
	response.Success(c, nil)
}
