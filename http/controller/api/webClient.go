package api

import (
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/http/response/api"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"github.com/lejianwen/rustdesk-api/v2/utils"
)

type WebClient struct {
}

const (
	// sharedPeerRateLimitPerIP 每 IP 每分钟允许的 shared-peer 查询次数。
	// /api/shared-peer 是匿名端点：合法 share_token 会直接进入 DB 查询，
	// 无限流时匿名来源可用随机 token 持续打 DB（存储/查询型 DoS）。
	// 合法场景是 web 客户端按分享链接查询，每 IP 每分钟 60 次已极宽裕。
	sharedPeerRateLimitPerIP = 60
	// shareTokenMaxLen share_token 最大长度。实际格式为 UUID（36 字符，
	// ShareByWebClient 生成），128 留足余量；超长 token 直接拒绝，
	// 不再进入 DB 查询（防超长参数探测/查询放大）。
	shareTokenMaxLen = 128
)

const (
	// webClientPageSize 是组装 /server-config 完整载荷时的分页大小。
	webClientPageSize = 1000
	// webClientMaxEntries 是单次 /server-config 响应的安全上限。
	// Issue #30 finding 19：载荷现在完整返回用户的地址簿与设备
	// （不再固定 1000 条静默截断）；该上限仅防止极端账号造成无界
	// 内存与响应体积，触达上限时记录告警而非静默丢弃。
	webClientMaxEntries = 50000
)

// listAllAddressBooks 逐页取完一个属主/集合的地址簿。超过
// webClientMaxEntries 的截断会记录告警（此前为静默截断）。
func listAllAddressBooks(ownerID, collectionID uint) []*model.AddressBook {
	all := make([]*model.AddressBook, 0)
	total := int64(-1)
	for page := uint(1); ; page++ {
		res := service.AllService.AddressBookService.ListByUserIdAndCollectionId(ownerID, collectionID, page, webClientPageSize)
		all = append(all, res.AddressBooks...)
		total = res.Total
		if len(res.AddressBooks) < webClientPageSize || len(all) >= webClientMaxEntries {
			break
		}
	}
	if total >= 0 && int64(len(all)) < total {
		global.Logger.Warnf("web-client server-config truncated address book user=%d collection=%d: %d/%d entries (cap %d)",
			ownerID, collectionID, len(all), total, webClientMaxEntries)
	}
	return all
}

// listAllPeers 逐页取完一个用户的全部设备。超过 webClientMaxEntries
// 的截断会记录告警（此前为静默截断）。
func listAllPeers(userID uint) []*model.Peer {
	all := make([]*model.Peer, 0)
	total := int64(-1)
	for page := uint(1); ; page++ {
		res := service.AllService.PeerService.ListByUserIds([]uint{userID}, page, webClientPageSize)
		all = append(all, res.Peers...)
		total = res.Total
		if len(res.Peers) < webClientPageSize || len(all) >= webClientMaxEntries {
			break
		}
	}
	if total >= 0 && int64(len(all)) < total {
		global.Logger.Warnf("web-client server-config truncated devices user=%d: %d/%d entries (cap %d)",
			userID, len(all), total, webClientMaxEntries)
	}
	return all
}

// ServerConfig 服务配置
// @Tags WEBCLIENT
// @Summary 服务配置
// @Description 服务配置,给webclient提供api-server
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /server-config [get]
// @Security token
func (i *WebClient) ServerConfig(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)

	peers := map[string]*api.WebClientPeerPayload{}
	addressBooks := make([]*api.WebClientAddressBookPayload, 0)
	addAddressBook := func(owner *model.User, collectionID uint, name string, rule int) {
		guid := fmt.Sprintf("%d-%d-%d", owner.GroupId, owner.Id, collectionID)
		profile := &api.WebClientAddressBookPayload{
			Guid: guid, Name: name, Owner: owner.Username, Rule: rule, Tags: make([]string, 0),
		}
		seenTags := map[string]bool{}
		for _, ab := range listAllAddressBooks(owner.Id, collectionID) {
			for _, tag := range api.WebClientAddressBookTags(ab) {
				if tag != "" && !seenTags[tag] {
					profile.Tags = append(profile.Tags, tag)
					seenTags[tag] = true
				}
			}
			pp, exists := peers[ab.Id]
			if !exists {
				pp = &api.WebClientPeerPayload{}
				pp.FromAddressBook(ab)
				peers[ab.Id] = pp
			}
			pp.MergeAddressBook(ab, guid)
		}
		addressBooks = append(addressBooks, profile)
	}

	addAddressBook(u, 0, u.Username, model.ShareAddressBookRuleRuleFullControl)
	// Issue #30 re-review 3d77c1f8 #19 + d2d12332 P2-8: enumerate ALL owned
	// collections, and propagate a read failure instead of returning a partial
	// config as a successful response.
	collections, err := service.AllService.AddressBookService.ListAllCollectionsByUserId(u.Id)
	if err != nil {
		response.Error(c, err.Error())
		return
	}
	for _, collection := range collections {
		addAddressBook(u, collection.Id, collection.Name, model.ShareAddressBookRuleRuleFullControl)
	}

	maxRules := map[uint]int{}
	readRules, err := service.AllService.AddressBookService.CollectionReadRules(u)
	if err != nil {
		response.Error(c, err.Error())
		return
	}
	for _, rule := range readRules {
		if rule.Rule > maxRules[rule.CollectionId] {
			maxRules[rule.CollectionId] = rule.Rule
		}
	}
	sharedCollections, err := service.AllService.AddressBookService.ListCollectionByIds(utils.Keys(maxRules))
	if err != nil {
		response.Error(c, err.Error())
		return
	}
	// Issue #30 re-review 564f41f3 P2-6: load the shared-collection owners with
	// the batch query that returns an error, instead of InfoById (which swallows
	// a DB failure and would silently drop a shared collection whose owner could
	// not be loaded). Only an owner confirmed absent is skipped; a read failure
	// is propagated so a partial config is never returned as success.
	ownerById := make(map[uint]*model.User)
	if len(sharedCollections) > 0 {
		ownerIds := make([]uint, 0, len(sharedCollections))
		for _, collection := range sharedCollections {
			ownerIds = append(ownerIds, collection.UserId)
		}
		owners, listErr := service.AllService.UserService.ListByIds(ownerIds)
		if listErr != nil {
			response.Error(c, listErr.Error())
			return
		}
		for _, owner := range owners {
			ownerById[owner.Id] = owner
		}
	}
	for _, collection := range sharedCollections {
		owner := ownerById[collection.UserId]
		if owner == nil || owner.Id == 0 || owner.Id == u.Id {
			continue
		}
		addAddressBook(owner, collection.Id, collection.Name, maxRules[collection.Id])
	}

	for _, device := range listAllPeers(u.Id) {
		if existing, ok := peers[device.Id]; ok {
			existing.Managed = true
			existing.Info.Online = device.LastOnlineTime > time.Now().Add(-90*time.Second).Unix()
			existing.Info.LastOnlineTime = device.LastOnlineTime
			if existing.Info.Alias == "" {
				existing.Info.Alias = device.Alias
			}
			if existing.Info.Username == "" {
				existing.Info.Username = device.Username
			}
			if existing.Info.Hostname == "" {
				existing.Info.Hostname = device.Hostname
			}
			if existing.Info.Platform == "" {
				existing.Info.Platform = service.AllService.AddressBookService.PlatformFromOs(device.Os)
			}
			continue
		}
		pp := &api.WebClientPeerPayload{}
		pp.FromPeer(device)
		pp.Info.Platform = service.AllService.AddressBookService.PlatformFromOs(device.Os)
		peers[device.Id] = pp
	}
	response.Success(
		c,
		gin.H{
			"id_server":     global.Config.Rustdesk.IdServer,
			"key":           global.Config.Rustdesk.Key,
			"peers":         peers,
			"address_books": addressBooks,
		},
	)
}

// SharedPeer 分享的peer
// @Tags WEBCLIENT
// @Summary 分享的peer
// @Description 分享的peer
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /shared-peer [post]
func (i *WebClient) SharedPeer(c *gin.Context) {
	// IP 级前置限流：位于任何 JSON 解码之前（与 audit/heartbeat/sysinfo 一致）——
	// 合法 share_token 会直接触发 DB 查询，匿名随机 token 洪水必须被配额拦下
	if !global.RateLimiter.Allow("shared-peer:"+c.ClientIP(), sharedPeerRateLimitPerIP, time.Minute) {
		response.Fail(c, 101, "too many requests")
		return
	}
	j := &gin.H{}
	// 修复：此前忽略绑定错误，且 share_token 直接无类型断言转换——
	// 请求体为 {} 或 share_token 非字符串时 .(string) 直接 panic
	//（Gin Recovery 拦截后返回 500，可被用于 500/日志型 DoS）
	if err := c.ShouldBindJSON(j); err != nil {
		response.Fail(c, 101, "invalid request body")
		return
	}
	t, ok := (*j)["share_token"].(string)
	if !ok || t == "" {
		response.Fail(c, 101, "share_token is required")
		return
	}
	// 长度上限：实际 token 为 UUID（36 字符），超长直接拒绝、不进入 DB 查询
	if len(t) > shareTokenMaxLen {
		response.Fail(c, 101, "invalid share_token")
		return
	}
	sr := service.AllService.AddressBookService.SharedPeer(t)
	if sr == nil || sr.Id == 0 {
		response.Fail(c, 101, "share not found")
		return
	}
	// Issue #30 finding 24: revocation policy — a share is only valid while
	// its owner account is enabled. Disabled (or deleted) owners lose their
	// shares immediately, without waiting for expiry.
	owner := service.AllService.UserService.InfoById(sr.UserId)
	if owner == nil || owner.Id == 0 || owner.Status != model.COMMON_STATUS_ENABLE {
		response.Fail(c, 101, "share not found")
		return
	}
	if sr.Expire != 0 {
		//判断是否过期,created_at + expire > now
		ca := time.Time(sr.CreatedAt)
		if ca.Add(time.Second * time.Duration(sr.Expire)).Before(time.Now()) {
			response.Fail(c, 101, "share expired")
			return
		}
	}

	ab := service.AllService.AddressBookService.InfoByUserIdAndId(sr.UserId, sr.PeerId)
	if ab.RowId == 0 {
		response.Fail(c, 101, "peer not found")
		return
	}
	pp := &api.WebClientPeerPayload{}
	pp.FromShareRecord(sr)
	pp.Info.Username = ab.Username
	pp.Info.Hostname = ab.Hostname
	response.Success(c, gin.H{
		"id_server": global.Config.Rustdesk.IdServer,
		"key":       global.Config.Rustdesk.Key,
		"peer":      pp,
	})
}
