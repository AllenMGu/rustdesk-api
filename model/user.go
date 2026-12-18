package model

const (
	AuthSourceLocal = "local"
	AuthSourceLDAP  = "ldap"
	AuthSourceOAuth = "oauth"
)

type User struct {
	IdModel
	Username string `json:"username" gorm:"default:'';not null;uniqueIndex"`
	Email    string `json:"email" gorm:"default:'';not null;index"`
	// Email	string     	`json:"email" `
	Password         string `json:"-" gorm:"default:'';not null;"`
	AuthSource       string `json:"-" gorm:"size:16;default:'';not null;"` // empty = legacy, not classified
	IsEmergencyAdmin bool   `json:"-" gorm:"default:false;not null;index"`
	// LdapAdminManaged records that the administrator role was granted by the
	// configured LDAP admin group. When that group is removed from the
	// configuration the directory can no longer verify the role, and session
	// checks fail closed for marked accounts until an operator reconfigures
	// the group or demotes the account.
	LdapAdminManaged bool       `json:"-" gorm:"default:false;not null;index"`
	Nickname         string     `json:"nickname" gorm:"default:'';not null;"`
	Avatar           string     `json:"avatar" gorm:"default:'';not null;"`
	GroupId          uint       `json:"group_id" gorm:"default:0;not null;index"`
	IsAdmin          *bool      `json:"is_admin" gorm:"default:0;not null;"`
	Status           StatusCode `json:"status" gorm:"default:1;not null;"`
	Remark           string     `json:"remark" gorm:"default:'';not null;"`
	TimeModel
}

// BeforeSave 钩子用于确保 email 字段有合理的默认值
//func (u *User) BeforeSave(tx *gorm.DB) (err error) {
//	// 如果 email 为空，设置为默认值
//	if u.Email == "" {
//		u.Email = fmt.Sprintf("%s@example.com", u.Username)
//	}
//	return nil
//}

type UserList struct {
	Users []*User `json:"list,omitempty"`
	Pagination
}

// UserDTO is the minimal-field projection of an account for directory
// listing (Issue #30 finding 07). Contact details and internal remarks stay
// on the admin-only Detail record used by the edit form.
type UserDTO struct {
	Id       uint       `json:"id"`
	Username string     `json:"username"`
	Nickname string     `json:"nickname"`
	GroupId  uint       `json:"group_id"`
	IsAdmin  *bool      `json:"is_admin"`
	Status   StatusCode `json:"status"`
	TimeModel
}

func NewUserDTO(u *User) UserDTO {
	return UserDTO{
		Id:        u.Id,
		Username:  u.Username,
		Nickname:  u.Nickname,
		GroupId:   u.GroupId,
		IsAdmin:   u.IsAdmin,
		Status:    u.Status,
		TimeModel: u.TimeModel,
	}
}

type UserDTOList struct {
	Users []UserDTO `json:"list,omitempty"`
	Pagination
}

var UserRouteNames = []string{
	"MyTagList", "MyAddressBookList", "MyInfo", "MyAddressBookCollection", "MyPeer", "MyShareRecordList", "MyLoginLog",
}
var AdminRouteNames = []string{"*"}
