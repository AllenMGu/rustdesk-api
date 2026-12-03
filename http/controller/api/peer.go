package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/lejianwen/rustdesk-api/v2/global"
	requstform "github.com/lejianwen/rustdesk-api/v2/http/request/api"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"net/http"
)

type Peer struct {
}

// SysInfo
// @Tags System
// @Summary 提交系统信息
// @Description 提交系统信息
// @Accept  json
// @Produce  json
// @Param body body requstform.PeerForm true "系统信息表单"
// @Success 200 {string} string "SYSINFO_UPDATED,ID_NOT_FOUND"
// @Failure 500 {object} response.ErrorResponse
// @Router /sysinfo [post]
func (p *Peer) SysInfo(c *gin.Context) {
	clientIP := c.ClientIP()
	limits := global.Config.Telemetry.WithDefaults()
	if !global.RateLimiter.Allow("sysinfo-ip:"+clientIP, limits.SysInfoPerIP, time.Minute) {
		sysInfoThrottled(c, "ip_limit")
		return
	}
	var form requstform.PeerForm
	if err := c.ShouldBindBodyWith(&form, binding.JSON); err != nil {
		global.RecordTelemetryDrop("sysinfo", "invalid_body")
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	form.Id, form.Uuid = strings.TrimSpace(form.Id), strings.TrimSpace(form.Uuid)
	if err := requstform.ValidatePeerIdentity(form.Id, form.Uuid); err != nil {
		global.RecordTelemetryDrop("sysinfo", "invalid_identity")
		response.Error(c, response.TranslateMsg(c, "ParamsError")+" "+err.Error())
		return
	}
	peers := service.AllService.PeerService
	peer, err := peers.LookupDevice(form.Id)
	if err != nil {
		global.RecordTelemetryDrop("sysinfo", "identity_lookup_failed")
		response.Error(c, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	if form.Uuid == "" || (peer != nil && (peer.Id != form.Id || (peer.Uuid != "" && peer.Uuid != form.Uuid))) {
		global.RecordTelemetryDrop("sysinfo", "invalid_identity")
		c.String(http.StatusForbidden, "UNAUTHORIZED")
		return
	}
	if peer == nil || peer.Uuid == "" {
		if !global.RateLimiter.Allow("sysinfo-register:"+clientIP, limits.SysInfoRegistrationPerIP, time.Minute) {
			sysInfoThrottled(c, "registration_limit")
			return
		}
	} else if !global.DeviceRateLimiter.Allow("sysinfo-device:"+peer.Id, limits.SysInfoPerDevice, time.Minute) {
		sysInfoThrottled(c, "device_limit")
		return
	}

	update := form.ToPeer()
	if peer == nil {
		err = peers.Create(update)
	} else {
		if peer.Uuid == "" && !peers.BindLegacyDeviceIdentity(peer.RowId, form.Uuid) {
			global.RecordTelemetryDrop("sysinfo", "legacy_bind_failed")
			c.String(http.StatusForbidden, "UNAUTHORIZED")
			return
		}
		update.RowId = peer.RowId
		err = peers.UpdateSystemInfo(update)
	}
	if err != nil {
		global.RecordTelemetryDrop("sysinfo", "db_write_failed")
		response.Error(c, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	if peer == nil || (peer.UserId == 0 && !peer.InitialClaimClosed && peer.AllowsSelfClaim()) {
		if err := peers.FinalizeInitialDeviceClaim(form.Id, form.Uuid); err != nil {
			global.RecordTelemetryDrop("sysinfo", "pending_claim_failed")
			response.Error(c, response.TranslateMsg(c, "OperationFailed"))
			return
		}
	}
	//SYSINFO_UPDATED 上传成功
	//ID_NOT_FOUND 下次心跳会上传
	//直接响应文本
	c.String(http.StatusOK, "SYSINFO_UPDATED")
}

func sysInfoThrottled(c *gin.Context, reason string) {
	global.RecordTelemetryDrop("sysinfo", reason)
	c.Header("Retry-After", "60")
	response.Error(c, response.TranslateMsg(c, "TooManyRequests"))
}

// SysInfoVer
// @Tags System
// @Summary 获取系统版本信息
// @Description 获取系统版本信息
// @Accept  json
// @Produce  json
// @Success 200 {string} string ""
// @Failure 500 {object} response.ErrorResponse
// @Router /sysinfo_ver [post]
func (p *Peer) SysInfoVer(c *gin.Context) {
	//读取resources/version文件
	v := service.AllService.AppService.GetAppVersion()
	// 加上启动时间，方便client上传信息
	v = fmt.Sprintf("%s\n%s", v, service.AllService.AppService.GetStartTime())
	c.String(http.StatusOK, v)
}
