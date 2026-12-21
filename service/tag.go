package service

import (
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

type TagService struct {
}

func (s *TagService) Info(id uint) *model.Tag {
	p := &model.Tag{}
	DB.Where("id = ?", id).First(p)
	return p
}
func (s *TagService) InfoByUserIdAndNameAndCollectionId(userid uint, name string, cid uint) *model.Tag {
	p := &model.Tag{}
	DB.Where("user_id = ? and name = ? and collection_id = ?", userid, name, cid).First(p)
	return p
}

func (s *TagService) ListByUserId(userId uint) (res *model.TagList) {
	res = s.List(1, 1000, func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
	})
	return
}
func (s *TagService) ListByUserIdAndCollectionId(userId, cid uint) (res *model.TagList) {
	res = s.List(1, 1000, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", userId, cid)
		tx.Order("name asc")
	})
	return
}

// UpdateTags synchronizes the tags of the legacy (default) address book.
// Issue #30 finding 12: collection-scoped — tags belonging to custom
// collections are never read, modified, or deleted through this path, and
// the whole sync runs in one transaction with error propagation.
func (s *TagService) UpdateTags(userId uint, tags map[string]uint) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		return s.updateTagsTx(tx, userId, tags)
	})
}

func (s *TagService) updateTagsTx(tx *gorm.DB, userId uint, tags map[string]uint) error {
	//先查询所有tag（仅限该用户的默认集合）
	var allTags []*model.Tag
	if err := tx.Where("user_id = ? AND collection_id = ?", userId, 0).Find(&allTags).Error; err != nil {
		return err
	}
	for _, t := range allTags {
		if _, ok := tags[t.Name]; !ok {
			//删除（限定到目标用户的默认集合行）
			if err := tx.Where("id = ? AND user_id = ? AND collection_id = ?", t.Id, userId, 0).
				Delete(&model.Tag{}).Error; err != nil {
				return err
			}
		} else {
			if tags[t.Name] != t.Color {
				//更新
				if err := tx.Model(&model.Tag{}).
					Where("id = ? AND user_id = ? AND collection_id = ?", t.Id, userId, 0).
					Update("color", tags[t.Name]).Error; err != nil {
					return err
				}
			}
			//移除
			delete(tags, t.Name)
		}
	}
	//新增（默认集合）
	for tag, color := range tags {
		t := &model.Tag{}
		t.Name = tag
		t.Color = color
		t.UserId = userId
		t.CollectionId = 0
		if err := tx.Create(t).Error; err != nil {
			return err
		}
	}
	return nil
}

// InfoById 根据用户id取用户信息
func (s *TagService) InfoById(id uint) *model.Tag {
	u := &model.Tag{}
	DB.Where("id = ?", id).First(u)
	return u
}

func (s *TagService) List(page, pageSize uint, where func(tx *gorm.DB)) (res *model.TagList) {
	res = &model.TagList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.Tag{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.Tags)
	return
}

// Create 创建
func (s *TagService) Create(u *model.Tag) error {
	res := DB.Create(u).Error
	return res
}
func (s *TagService) Delete(u *model.Tag) error {
	return DB.Delete(u).Error
}

// Update 更新
func (s *TagService) Update(u *model.Tag) error {
	return DB.Model(u).Select("*").Omit("created_at").Updates(u).Error
}
