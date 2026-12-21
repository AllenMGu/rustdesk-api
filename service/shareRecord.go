package service

import (
	"errors"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

type ShareRecordService struct {
}

// Share lifecycle constants (Issue #30 finding 24). Shares expire by
// default; permanence requires explicit authorization.
const (
	// DefaultShareExpireSeconds is the lifetime applied to shares that do
	// not request an explicit expiry.
	DefaultShareExpireSeconds int64 = 24 * 3600

	// PermanentShareExpire is the stored value for an explicitly authorized
	// permanent share; 0 keeps the existing SharedPeer consumption semantics.
	PermanentShareExpire int64 = 0
)

// NormalizeShareExpiry resolves the share lifetime (Issue #30 finding 24):
// a negative expiry is rejected, permanence requires the explicit
// authorization flag (and cannot be combined with an explicit expiry), and
// an omitted expiry defaults to DefaultShareExpireSeconds instead of
// silently creating a permanent share.
func NormalizeShareExpiry(permanent bool, expire int64) (int64, error) {
	if expire < 0 {
		return 0, errors.New("share expire must not be negative")
	}
	if permanent && expire > 0 {
		return 0, errors.New("permanent shares cannot carry an explicit expire")
	}
	if permanent {
		return PermanentShareExpire, nil
	}
	if expire == 0 {
		return DefaultShareExpireSeconds, nil
	}
	return expire, nil
}

// InfoById 根据用户id取用户信息
func (srs *ShareRecordService) InfoById(id uint) *model.ShareRecord {
	u := &model.ShareRecord{}
	DB.Where("id = ?", id).First(u)
	return u
}

func (srs *ShareRecordService) List(page, pageSize uint, where func(tx *gorm.DB)) (res *model.ShareRecordList) {
	res = &model.ShareRecordList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.ShareRecord{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.ShareRecords)
	return
}

// Create 创建
func (srs *ShareRecordService) Create(u *model.ShareRecord) error {
	res := DB.Create(u).Error
	return res
}
func (srs *ShareRecordService) Delete(u *model.ShareRecord) error {
	return DB.Delete(u).Error
}

// Update 更新
func (srs *ShareRecordService) Update(u *model.ShareRecord) error {
	return DB.Model(u).Updates(u).Error
}

func (srs *ShareRecordService) BatchDelete(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.ShareRecord{}).Error
}
