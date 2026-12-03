package service

import (
	"errors"
	"strings"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

type PeerService struct {
}

// FindById 根据id查找
func (ps *PeerService) FindById(id string) *model.Peer {
	p := &model.Peer{}
	DB.Where("id = ?", id).First(p)
	return p
}
func (ps *PeerService) FindByUuid(uuid string) *model.Peer {
	p := &model.Peer{}
	DB.Where("uuid = ?", uuid).First(p)
	return p
}
func (ps *PeerService) InfoByRowId(id uint) *model.Peer {
	p := &model.Peer{}
	DB.Where("row_id = ?", id).First(p)
	return p
}

// setDeviceOwner uses an exact identity and a conditional update of one row.
// A duplicate legacy ID or an identity mismatch leaves ownership unchanged.
func setDeviceOwner(tx *gorm.DB, deviceID, uuid string, oldOwner, newOwner uint) (bool, error) {
	deviceID, uuid = strings.TrimSpace(deviceID), strings.TrimSpace(uuid)
	if deviceID == "" || uuid == "" || oldOwner == newOwner {
		return false, nil
	}
	var peers []model.Peer
	if err := tx.Select("row_id", "id", "uuid", "user_id").Where("id = ?", deviceID).Limit(2).Find(&peers).Error; err != nil {
		return false, err
	}
	if len(peers) != 1 || peers[0].Id != deviceID || peers[0].Uuid != uuid || peers[0].UserId != oldOwner {
		return false, nil
	}
	result := matchDeviceIdentity(tx.Model(&model.Peer{}), deviceID, uuid).
		Where("row_id = ? AND user_id = ?", peers[0].RowId, oldOwner).Update("user_id", newOwner)
	return result.RowsAffected == 1, result.Error
}

func matchDeviceIdentity(tx *gorm.DB, id, uuid string) *gorm.DB {
	// The default MySQL collation can match case variants of a device's UUID.
	if tx.Dialector.Name() == "mysql" {
		return tx.Where("CAST(id AS BINARY) = ? AND CAST(uuid AS BINARY) = ?", id, uuid)
	}
	return tx.Where("id = ? AND uuid = ?", id, uuid)
}

// TransferDeviceOwner changes an existing binding only when the expected
// owner and device identity still match. Only a current administrator can transfer it.
func (ps *PeerService) TransferDeviceOwner(actor *model.User, deviceID, uuid string, oldOwner, newOwner uint) (bool, error) {
	if actor == nil || actor.IsAdmin == nil || !*actor.IsAdmin {
		return false, nil
	}
	if newOwner != 0 {
		var user model.User
		if err := DB.First(&user, newOwner).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return false, nil
			}
			return false, err
		}
	}
	return setDeviceOwner(DB, deviceID, uuid, oldOwner, newOwner)
}

// LookupDevice rejects ambiguous IDs in legacy databases that lack the unique index.
func (ps *PeerService) LookupDevice(id string) (*model.Peer, error) {
	var peers []model.Peer
	if err := DB.Where("id = ?", id).Limit(2).Find(&peers).Error; err != nil {
		return nil, err
	}
	if len(peers) > 1 {
		return nil, errors.New("ambiguous device ID")
	}
	if len(peers) == 0 {
		return nil, nil
	}
	return &peers[0], nil
}

// CheckDeviceIdentity verifies the exact, case-sensitive ID and UUID without writing to the database.
func (ps *PeerService) CheckDeviceIdentity(id, uuid string) (bool, error) {
	id, uuid = strings.TrimSpace(id), strings.TrimSpace(uuid)
	if id == "" || uuid == "" {
		return false, nil
	}
	peer, err := ps.LookupDevice(id)
	return peer != nil && peer.Id == id && peer.Uuid == uuid, err
}

func (ps *PeerService) VerifyDeviceIdentity(id, uuid string) bool {
	valid, err := ps.CheckDeviceIdentity(id, uuid)
	return err == nil && valid
}

// BindLegacyDeviceIdentity 为尚未绑定 uuid 的既有 peer 做一次性绑定，
// 仅允许 /api/sysinfo（设备自报系统信息的端点）调用：
// peer 行必须存在、Uuid 为空、上报的 uuid 非空，绑定后立即生效。
// 已绑定 uuid 的 peer 一律拒绝改绑（uuid 是设备稳定标识，不允许被改写）。
//
// 并发安全：绑定用单条带条件的 UPDATE（CAS，compare-and-swap）完成，
// 而不是"先查再改"——两个并发请求同时看到空 uuid 时，只有第一个的
// UPDATE 命中行（RowsAffected==1），第二个因 uuid 已非空而命中 0 行失败，
// 从而保证"一次性绑定"在竞态下依然成立。
//
// 按主键 row_id 做 CAS，而不是业务 id：旧库若存在同 id 多行
// （唯一索引尚未建成），按 id 的 UPDATE 会一次改动多行，且
// RowsAffected != 1 的"失败"返回时副作用已经发生；按 row_id 则
// 永远至多命中一行，失败零副作用。
func (ps *PeerService) BindLegacyDeviceIdentity(rowId uint, uuid string) bool {
	uuid = strings.TrimSpace(uuid)
	if rowId == 0 || uuid == "" {
		return false
	}
	res := DB.Model(&model.Peer{}).
		Where("row_id = ? AND (uuid = '' OR uuid IS NULL)", rowId).
		Update("uuid", uuid)
	if res.Error != nil {
		return false
	}
	return res.RowsAffected == 1
}

// EraseUserId 清除用户id, 用于用户删除
func (ps *PeerService) EraseUserId(userId uint) error {
	return DB.Model(&model.Peer{}).Where("user_id = ?", userId).Update("user_id", 0).Error
}

// ListByUserIds 根据用户id取列表
func (ps *PeerService) ListByUserIds(userIds []uint, page, pageSize uint) (res *model.PeerList) {
	res = &model.PeerList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.Peer{})
	tx.Where("user_id in (?)", userIds)
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.Peers)
	return
}

func (ps *PeerService) List(page, pageSize uint, where func(tx *gorm.DB)) (res *model.PeerList) {
	res = &model.PeerList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.Peer{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.Peers)
	return
}

// ListFilterByUserId 根据用户id过滤Peer列表
func (ps *PeerService) ListFilterByUserId(page, pageSize uint, where func(tx *gorm.DB), userId uint) (res *model.PeerList) {
	userWhere := func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
		// 如果还有额外的筛选条件，执行它
		if where != nil {
			where(tx)
		}
	}
	return ps.List(page, pageSize, userWhere)
}

// Create 创建
func (ps *PeerService) Create(u *model.Peer) error {
	res := DB.Create(u).Error
	return res
}

// UpdateSystemInfo writes telemetry fields without changing device identity or ownership.
func (ps *PeerService) UpdateSystemInfo(peer *model.Peer) error {
	return matchDeviceIdentity(DB.Model(peer), peer.Id, peer.Uuid).
		Omit("Id", "Uuid", "UserId", "User", "GroupId", "Alias", "LastOnlineTime", "LastOnlineIp").Updates(peer).Error
}

// Delete 删除, 同时也应该删除token
func (ps *PeerService) Delete(u *model.Peer) error {
	uuid := u.Uuid
	err := DB.Delete(u).Error
	if err != nil {
		return err
	}
	// 删除token
	return AllService.UserService.FlushTokenByUuid(uuid)
}

// GetUuidListByIDs 根据ids获取uuid列表
func (ps *PeerService) GetUuidListByIDs(ids []uint) ([]string, error) {
	var uuids []string
	err := DB.Model(&model.Peer{}).
		Where("row_id in (?)", ids).
		Pluck("uuid", &uuids).Error
	//过滤uuids中的空字符串
	var newUuids []string
	for _, uuid := range uuids {
		if uuid != "" {
			newUuids = append(newUuids, uuid)
		}
	}
	return newUuids, err
}

// BatchDelete 批量删除, 同时也应该删除token
func (ps *PeerService) BatchDelete(ids []uint) error {
	uuids, err := ps.GetUuidListByIDs(ids)
	err = DB.Where("row_id in (?)", ids).Delete(&model.Peer{}).Error
	if err != nil {
		return err
	}
	// 删除token
	return AllService.UserService.FlushTokenByUuids(uuids)
}

// Update 更新
func (ps *PeerService) Update(u *model.Peer) error {
	return DB.Model(u).Updates(u).Error
}
