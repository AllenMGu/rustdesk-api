package model

// DatabaseVersion 是本服务迁移到并要求的架构版本。放在 model 包（而非 cmd）
// 以便 API 健康端点能对照"运行中二进制所要求的版本"校验数据库（Issue #30
// 复审 P2-5）；cmd/apimain.go 将其别名为自己的迁移目标版本。
//
// 274：新增 initialization_markers 表并回填存量库标记（Issue #30 复审
// 1e6504d0 P1-1）。273 → 273 会让迁移整体跳过，旧库将缺少新表，启动时
// ensureInitialAdmin 查询该表直接报错终止。
//
// 说明：Issue #30 复审过程中曾以 275/276 临时增设 address_book_sync_snapshots
// 表（旧版地址簿写回删除范围的读取快照），该方案最终被放弃——按"载荷缺项"
// 推断删除无法在不绑定读取版本的前提下区分"客户端读到后删除"与"客户端从未
// 读到"，而旧协议（AddressBookFormData 仅 tags/peers/tag_colors）无法携带版本。
// 旧版写回遂改为仅 upsert（不推断删除），快照模型不再迁移，版本号回到 274。
const DatabaseVersion = 274

type Version struct {
	IdModel
	Version uint `json:"version" gorm:"default:0;not null;"`
	TimeModel
}
