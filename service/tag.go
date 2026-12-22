package service

import (
	"errors"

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
	// Issue #30 re-review 576786b1 P1-2: 标签删除范围对照读取历史确认，与设备
	// 同一机制。仅删除"匹配读取确实返回过、且载荷未保留"的标签；GET 之后由其他
	// 客户端新增、或编辑客户端从未读到的标签一律保留。匹配读取分歧或无匹配读取
	// 时拒绝整笔同步（调用方事务回滚设备变更）。
	var snapshot model.AddressBookSyncSnapshot
	if err := tx.Where("user_id = ?", userId).First(&snapshot).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrLegacySyncSnapshotMissing
		}
		return err
	}
	existingTagNames := make(map[string]struct{}, len(allTags))
	for _, t := range allTags {
		existingTagNames[t.Name] = struct{}{}
	}
	keptTagNames := make(map[string]struct{}, len(tags))
	for name := range tags {
		if _, ok := existingTagNames[name]; ok {
			keptTagNames[name] = struct{}{}
		}
	}
	candidateLists := make([][]string, 0, len(snapshot.Reads))
	for _, r := range snapshot.Reads {
		candidateLists = append(candidateLists, r.TagNames)
	}
	deleteTagNames, err := confirmLegacySyncDeletions(candidateLists, keptTagNames, existingTagNames)
	if err != nil {
		return err
	}
	deleteTagNameSet := make(map[string]struct{}, len(deleteTagNames))
	for _, n := range deleteTagNames {
		deleteTagNameSet[n] = struct{}{}
	}
	for _, t := range allTags {
		if _, del := deleteTagNameSet[t.Name]; del {
			//删除（限定到目标用户的默认集合行）
			if err := tx.Where("id = ? AND user_id = ? AND collection_id = ?", t.Id, userId, 0).
				Delete(&model.Tag{}).Error; err != nil {
				return err
			}
		} else if _, ok := tags[t.Name]; ok {
			if tags[t.Name] != t.Color {
				//更新
				if err := tx.Model(&model.Tag{}).
					Where("id = ? AND user_id = ? AND collection_id = ?", t.Id, userId, 0).
					Update("color", tags[t.Name]).Error; err != nil {
					return err
				}
			}
			//移除（已处理，新增阶段跳过）
			delete(tags, t.Name)
		}
		// 其余：载荷未保留且未经读取历史确认 → 保留（不删除）。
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
