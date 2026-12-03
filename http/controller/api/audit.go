package api

import (
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/lejianwen/rustdesk-api/v2/global"
	request "github.com/lejianwen/rustdesk-api/v2/http/request/api"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/model"
	"github.com/lejianwen/rustdesk-api/v2/service"
	"gorm.io/gorm"
)

type Audit struct {
}

// Audit POST responses retain the desktop client's acknowledgement. The drop
// counters record failures separately because the client has no retry contract.
func auditRequest(c *gin.Context, endpoint string, form any, identity func() (string, string), write func() string) {
	limits := global.Config.Telemetry.WithDefaults()
	if !global.RateLimiter.Allow("audit-ip:"+c.ClientIP(), limits.AuditPerIP, time.Minute) {
		global.RecordTelemetryDrop(endpoint, "ip_limit")
		return
	}
	if err := c.ShouldBindBodyWith(form, binding.JSON); err != nil {
		global.RecordTelemetryDrop(endpoint, "invalid_body")
		return
	}
	id, uuid := identity()
	if request.ValidatePeerIdentity(id, uuid) != nil || uuid == "" {
		global.RecordTelemetryDrop(endpoint, "invalid_identity")
		return
	}
	valid, err := service.AllService.PeerService.CheckDeviceIdentity(id, uuid)
	if err != nil {
		global.RecordTelemetryDrop(endpoint, "identity_lookup_failed")
		return
	}
	if !valid {
		global.RecordTelemetryDrop(endpoint, "invalid_identity")
		return
	}
	if !global.DeviceRateLimiter.Allow("audit-device:"+id, limits.AuditPerDevice, time.Minute) {
		global.RecordTelemetryDrop(endpoint, "device_limit")
		return
	}
	if reason := write(); reason != "" {
		global.RecordTelemetryDrop(endpoint, reason)
	}
}

// AuditConn
// @Tags 审计
// @Summary 审计连接
// @Description 审计连接
// @Accept  json
// @Produce  json
// @Param body body request.AuditConnForm true "审计连接"
// @Success 200 {string} string ""
// @Failure 500 {object} response.Response
// @Router /audit/conn [post]
func (a *Audit) AuditConn(c *gin.Context) {
	var form request.AuditConnForm
	auditRequest(c, "audit_conn", &form, func() (string, string) {
		form.Id, form.Uuid = strings.TrimSpace(form.Id), strings.TrimSpace(form.Uuid)
		return form.Id, form.Uuid
	}, func() string {
		return storeAuditConn(&form)
	})
	response.Success(c, "")
}

func storeAuditConn(form *request.AuditConnForm) string {
	audits := service.AllService.AuditService
	if form.Action == model.AuditActionNew {
		if err := audits.CreateAuditConn(form.ToAuditConn()); err != nil {
			return "db_write_failed"
		}
		return ""
	}
	if form.Action != model.AuditActionClose && form.Action != "" {
		return "invalid_action"
	}
	connection, err := audits.InfoByPeerIdAndConnId(form.Id, form.ConnId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "connection_missing"
	}
	if err != nil {
		return "db_lookup_failed"
	}
	update := &model.AuditConn{IdModel: model.IdModel{Id: connection.Id}}
	if form.Action == model.AuditActionClose {
		update.CloseTime = time.Now().Unix()
	} else {
		audit := form.ToAuditConn()
		update.FromPeer = audit.FromPeer
		update.FromName = audit.FromName
		update.SessionId = audit.SessionId
		update.Type = audit.Type
	}
	if err := audits.UpdateAuditConn(update); err != nil {
		return "db_write_failed"
	}
	return ""
}

// AuditFile
// @Tags 审计
// @Summary 审计文件
// @Description 审计文件
// @Accept  json
// @Produce  json
// @Param body body request.AuditFileForm true "审计文件"
// @Success 200 {string} string ""
// @Failure 500 {object} response.Response
// @Router /audit/file [post]
func (a *Audit) AuditFile(c *gin.Context) {
	var form request.AuditFileForm
	auditRequest(c, "audit_file", &form, func() (string, string) {
		form.Id, form.Uuid = strings.TrimSpace(form.Id), strings.TrimSpace(form.Uuid)
		return form.Id, form.Uuid
	}, func() string {
		if err := service.AllService.AuditService.CreateAuditFile(form.ToAuditFile()); err != nil {
			return "db_write_failed"
		}
		return ""
	})
	response.Success(c, "")
}
