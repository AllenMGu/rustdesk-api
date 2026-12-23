package service

import (
	"errors"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

type TagService struct {
}

// ErrTagNotFound is returned by DeleteTagsByNameInTx when one of the requested
// tags does not exist, so the controller can map it to ItemNotFound. Issue #30
// re-review 3d77c1f8 #22.
var ErrTagNotFound = errors.New("tag not found")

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
	// Issue #30 re-review 81c086ca (option A): 旧版标签写回为"仅 upsert"——载荷中
	// 存在的标签被新增/更新，载荷中**缺席**的标签一律保留、不删除。此前"删除
	// 请求中缺少的标签"会误删 GET 截断之外的标签、GET 之后其他客户端新增的标签，
	// 乃至同名但 ID 已变化的重建标签（P1-2）；旧协议无法携带读取版本，删除范围
	// 无法确认。删除属于显式删除操作的职责，本端点不再承担。
	//先查询已有标签（仅限该用户的默认集合），更新载荷中同名标签的颜色。
	var allTags []*model.Tag
	if err := tx.Where("user_id = ? AND collection_id = ?", userId, 0).Find(&allTags).Error; err != nil {
		return err
	}
	for _, t := range allTags {
		if color, ok := tags[t.Name]; ok {
			if color != t.Color {
				//更新
				if err := tx.Model(&model.Tag{}).
					Where("id = ? AND user_id = ? AND collection_id = ?", t.Id, userId, 0).
					Update("color", color).Error; err != nil {
					return err
				}
			}
			//移除（已处理，新增阶段跳过）
			delete(tags, t.Name)
		}
		// 其余：载荷缺席 → 保留（不删除）。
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

// DeleteTagsByNameInTx deletes the named tags of one user/collection in a
// single transaction. Every tag must exist and every delete must succeed;
// otherwise the whole batch rolls back, so a mid-batch failure never leaves
// some tags deleted while others survive (Issue #30 re-review 3d77c1f8 #22 —
// the old per-item loop committed each delete as it went).
func (s *TagService) DeleteTagsByNameInTx(userid uint, cid uint, names []string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		for _, name := range names {
			// Issue #30 re-review d2d12332 P2-7: conditional delete scoped to the
			// user/collection/name predicate, requiring exactly one affected row.
			// RowsAffected==0 (missing or concurrently deleted) rolls the whole
			// batch back instead of silently committing the rest.
			res := tx.Where("user_id = ? and name = ? and collection_id = ?", userid, name, cid).Delete(&model.Tag{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrTagNotFound
			}
		}
		return nil
	})
}

// Update 更新
func (s *TagService) Update(u *model.Tag) error {
	return DB.Model(u).Select("*").Omit("created_at").Updates(u).Error
}
