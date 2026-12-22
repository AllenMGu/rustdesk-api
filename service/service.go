package service

import (
	"math"

	"github.com/lejianwen/rustdesk-api/v2/config"
	"github.com/lejianwen/rustdesk-api/v2/lib/jwt"
	"github.com/lejianwen/rustdesk-api/v2/lib/lock"
	"github.com/lejianwen/rustdesk-api/v2/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

type Service struct {
	//AdminService     *AdminService
	//AdminRoleService *AdminRoleService
	*UserService
	*AddressBookService
	*TagService
	*PeerService
	*GroupService
	*OauthService
	*LoginLogService
	*AuditService
	*ShareRecordService
	*ServerCmdService
	*LdapService
	*AppService
}

type Dependencies struct {
	Config *config.Config
	DB     *gorm.DB
	Logger *log.Logger
	Jwt    *jwt.Jwt
	Lock   *lock.Locker
}

var Config *config.Config
var DB *gorm.DB
var Logger *log.Logger
var Jwt *jwt.Jwt
var Lock lock.Locker

var AllService *Service

func New(c *config.Config, g *gorm.DB, l *log.Logger, j *jwt.Jwt, lo lock.Locker) *Service {
	Config = c
	DB = g
	Logger = l
	Jwt = j
	Lock = lo
	AllService = &Service{
		LdapService: NewLdapService(c.Ldap, l),
	}
	return AllService
}

// Pagination bounds (Issue #30 finding 18).
const (
	// defaultPageSize is used when a requester omits the page size.
	defaultPageSize = 10
	// MaxPageSize bounds untrusted page-size parameters. It is deliberately
	// generous: internal callers (e.g. the WebClient address-book listing)
	// legitimately page through up to 1000 rows.
	MaxPageSize = 1000
	// maxPaginationOffset keeps OFFSET/LIMIT values inside the signed 32-bit
	// range that every supported database driver accepts, on both 32-bit and
	// 64-bit platforms.
	maxPaginationOffset = int64(math.MaxInt32)
)

func Paginate(page, pageSize uint) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if page == 0 {
			page = 1
		}
		if pageSize == 0 {
			pageSize = defaultPageSize
		}
		// Issue #30 finding 18: bound untrusted page sizes and saturate the
		// computed offset into the signed 32-bit range. The previous uint
		// multiplication could wrap on 32-bit platforms and int() could go
		// negative for values near uint max, producing negative LIMIT/OFFSET
		// or unbounded row fetches.
		if pageSize > MaxPageSize {
			pageSize = MaxPageSize
		}
		// Issue #30 re-review P2-3: bound the offset computation itself so it
		// cannot overflow int64. On 64-bit platforms page can reach uint max,
		// where int64(page) turns negative for page >= 2^63, and the product
		// (page-1)*pageSize wraps for page beyond maxInt64/pageSize; a wrapped
		// (negative) product slips past the saturation check below and would
		// reach the driver as a negative OFFSET. Pages beyond the largest page
		// whose offset still fits saturate directly to the same bound.
		var offset int64
		if page > uint(maxPaginationOffset/int64(pageSize))+1 {
			offset = maxPaginationOffset
		} else {
			offset = (int64(page) - 1) * int64(pageSize)
			if offset > maxPaginationOffset {
				offset = maxPaginationOffset
			}
		}
		limit := int64(pageSize)
		if remaining := maxPaginationOffset - offset; limit > remaining {
			limit = remaining
		}
		return db.Offset(int(offset)).Limit(int(limit))
	}
}

func CommonEnable() func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("status = ?", model.COMMON_STATUS_ENABLE)
	}
}
