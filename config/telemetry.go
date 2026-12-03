package config

// Telemetry limits are requests per minute. Unset or nonpositive values use
// the defaults so an existing configuration retains abuse protection.
type Telemetry struct {
	SysInfoPerIP             int `mapstructure:"sysinfo-per-ip"`
	SysInfoRegistrationPerIP int `mapstructure:"sysinfo-registration-per-ip"`
	SysInfoPerDevice         int `mapstructure:"sysinfo-per-device"`
	AuditPerIP               int `mapstructure:"audit-per-ip"`
	AuditPerDevice           int `mapstructure:"audit-per-device"`
}

const (
	DefaultSysInfoPerIP             = 6000
	DefaultSysInfoRegistrationPerIP = 600
	DefaultSysInfoPerDevice         = 12
	DefaultAuditPerIP               = 12000
	DefaultAuditPerDevice           = 120
)

func (t Telemetry) WithDefaults() Telemetry {
	if t.SysInfoPerIP <= 0 {
		t.SysInfoPerIP = DefaultSysInfoPerIP
	}
	if t.SysInfoRegistrationPerIP <= 0 {
		t.SysInfoRegistrationPerIP = DefaultSysInfoRegistrationPerIP
	}
	if t.SysInfoPerDevice <= 0 {
		t.SysInfoPerDevice = DefaultSysInfoPerDevice
	}
	if t.AuditPerIP <= 0 {
		t.AuditPerIP = DefaultAuditPerIP
	}
	if t.AuditPerDevice <= 0 {
		t.AuditPerDevice = DefaultAuditPerDevice
	}
	return t
}
